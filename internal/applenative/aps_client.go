package applenative

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"net"
	"strconv"
	"sync"
	"time"

	"icloud-api/internal/netproxy"
)

const apsCourier = "1-courier.push.apple.com:5223"
const apsServerName = "courier.push.apple.com"
const apsALPN = "apns-security-v3"
const apsDefaultHeartbeat = 4 * time.Minute
const apsDefaultConnectTimeout = 30 * time.Second
const apsDefaultHandshakeTimeout = 15 * time.Second

var (
	ErrAPSCredential   = errors.New("APS_INVALID_CREDENTIAL")
	ErrAPSConnection   = errors.New("APS_CONNECTION_FAILED")
	ErrAPSTokenChanged = errors.New("APS_PUSH_TOKEN_CHANGED")
	idmsTopic          = sha1.Sum([]byte("com.apple.idmsauth"))
)

type APSCredentials struct {
	certificate *x509.Certificate
	key         *rsa.PrivateKey
}

func ParseAPSCredentials(cert, key []byte, now time.Time) (*APSCredentials, error) {
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil, ErrAPSCredential
	}
	privateKey, ok := pair.PrivateKey.(*rsa.PrivateKey)
	leaf := pair.Leaf
	if leaf == nil {
		leaf, err = x509.ParseCertificate(pair.Certificate[0])
	}
	if !ok || err != nil || now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return nil, ErrAPSCredential
	}
	return &APSCredentials{leaf, privateKey}, nil
}

func (c *APSCredentials) Subject() string     { return c.certificate.Subject.String() }
func (c *APSCredentials) NotAfter() time.Time { return c.certificate.NotAfter }

type APSDial func(context.Context, string, string) (net.Conn, error)

type apsCourierClient struct {
	dial             APSDial
	roots            *x509.CertPool
	heartbeat        time.Duration
	connectTimeout   time.Duration
	handshakeTimeout time.Duration
}

func apsJitteredHeartbeat(base time.Duration) time.Duration {
	if base <= 0 {
		return base
	}
	// ±11.67% (~±12%): for 60s heartbeat -> [53s, 67s].
	delta := base * 7 / 60
	if delta <= 0 {
		return base
	}
	minInterval := base - delta
	span := 2 * delta
	return minInterval + cryptoRandDuration(span+1)
}

func apsReadTimeout(heartbeat time.Duration) time.Duration {
	maxHeartbeat := heartbeat + heartbeat*7/60
	return maxHeartbeat + max(heartbeat/4, min(heartbeat, 30*time.Second))
}

// ListenAPS runs one Courier connection and stops when ctx is cancelled.
func ListenAPS(ctx context.Context, dial APSDial, creds *APSCredentials, token []byte, connected func([]byte) error, notice func(APSNotice)) error {
	return (apsCourierClient{
		dial:             dial,
		roots:            AppleRootCertPool(),
		heartbeat:        apsDefaultHeartbeat,
		connectTimeout:   apsDefaultConnectTimeout,
		handshakeTimeout: apsDefaultHandshakeTimeout,
	}).listen(ctx, creds, token, connected, notice)
}

func (c apsCourierClient) listen(ctx context.Context, creds *APSCredentials, token []byte, connected func([]byte) error, notice func(APSNotice)) error {
	connErr := func(err error) error {
		if pErr := ctx.Err(); pErr != nil {
			return pErr
		}
		return err
	}
	connectTimeout := c.connectTimeout
	if connectTimeout <= 0 {
		connectTimeout = apsDefaultConnectTimeout
	}
	handshakeTimeout := c.handshakeTimeout
	if handshakeTimeout <= 0 {
		handshakeTimeout = apsDefaultHandshakeTimeout
	}
	start, cancel := context.WithTimeout(ctx, connectTimeout)
	raw, conn, err := c.connect(start)
	cancel()
	if err != nil {
		if pErr := ctx.Err(); pErr != nil {
			return pErr
		}
		return ErrAPSConnection
	}
	closeRaw := sync.OnceFunc(func() { _ = raw.Close() })
	defer closeRaw()
	stop := context.AfterFunc(ctx, closeRaw)
	defer stop()
	if protocol := conn.ConnectionState().NegotiatedProtocol; protocol != "" && protocol != apsALPN {
		return connErr(ErrAPSConnection)
	}
	// Reserve an independent handshake budget for apsConnectCourier so dial/TLS
	// failover across candidate addresses cannot starve Courier handshake I/O.
	handshakeDeadline := time.Now().Add(handshakeTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(handshakeDeadline) {
		handshakeDeadline = ctxDeadline
	}
	if err := conn.SetReadDeadline(handshakeDeadline); err != nil {
		return connErr(ErrAPSConnection)
	}
	var writeMu sync.Mutex
	send := func(f apsFrame) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		writeDeadline := time.Now().Add(15 * time.Second)
		if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(writeDeadline) {
			writeDeadline = ctxDeadline
		}
		if err := conn.SetWriteDeadline(writeDeadline); err != nil {
			return connErr(ErrAPSConnection)
		}
		if err := writeAPSFrame(conn, f); err != nil {
			return connErr(ErrAPSConnection)
		}
		return nil
	}
	token, err = apsConnectCourier(creds, conn, send, token)
	if err != nil {
		return connErr(err)
	}
	defer clear(token)
	if err := ctx.Err(); err != nil {
		return err
	}
	// A successful write alone does not prove that Courier can still answer.
	readTimeout := apsReadTimeout(c.heartbeat)
	if err := conn.SetReadDeadline(time.Now().Add(readTimeout)); err != nil {
		return connErr(ErrAPSConnection)
	}
	if err := connected(token); err != nil {
		return connErr(err)
	}
	if err := send(apsFrame{apsWindow, []apsField{{1, []byte{1}}, {2, []byte{0x7f, 0xff, 0xff, 0xff}}}}); err != nil {
		return connErr(err)
	}
	if err := send(apsFrame{apsFilter, []apsField{{1, token}, {2, idmsTopic[:]}}}); err != nil {
		return connErr(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(readTimeout)); err != nil {
		return connErr(ErrAPSConnection)
	}
	ping, cancelPing := context.WithCancel(ctx)
	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		timer := time.NewTimer(apsJitteredHeartbeat(c.heartbeat))
		defer timer.Stop()
		for {
			select {
			case <-ping.Done():
				return
			case <-timer.C:
				if ping.Err() != nil {
					return
				}
				if send(apsFrame{command: apsKeepAlive}) != nil {
					closeRaw()
					return
				}
				timer.Reset(apsJitteredHeartbeat(c.heartbeat))
			}
		}
	}()
	defer func() {
		cancelPing()
		closeRaw()
		<-pingDone
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		frame, err := readAPSFrame(conn)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return ErrAPSConnection
		}
		if frame.command != apsPush {
			if frame.command == 13 {
				if err := conn.SetReadDeadline(time.Now().Add(readTimeout)); err != nil {
					return connErr(ErrAPSConnection)
				}
			}
			continue
		}
		id := frame.get(4)
		if len(id) != 4 {
			return connErr(ErrAPSConnection)
		}
		if err := conn.SetReadDeadline(time.Now().Add(readTimeout)); err != nil {
			return connErr(ErrAPSConnection)
		}
		if err := send(apsFrame{apsPushAck, []apsField{{1, token}, {4, id}, {8, []byte{0}}}}); err != nil {
			return connErr(err)
		}
		target := frame.get(1)
		if bytes.Equal(frame.get(2), idmsTopic[:]) && (len(target) == 0 || bytes.Equal(target, token)) {
			if event, diagnostic := decodeAPSNotice(frame.get(3)); diagnostic.FailedField == "" {
				notice(event)
			} else {
				diagnostic.log()
			}
		}
	}
}

type apsTLSConn interface {
	net.Conn
	ConnectionState() tls.ConnectionState
}

func (c apsCourierClient) connect(ctx context.Context) (net.Conn, apsTLSConn, error) {
	addresses := []string{apsCourier}
	for host := 2; host <= 4; host++ {
		addresses = append(addresses, strconv.Itoa(host)+"-courier.push.apple.com:5223")
	}
	for host := 1; host <= 4; host++ {
		addresses = append(addresses, strconv.Itoa(host)+"-courier.push.apple.com:443")
	}
	baseTLS := &tls.Config{
		ServerName:             apsServerName,
		NextProtos:             []string{apsALPN},
		MinVersion:             tls.VersionTLS12,
		RootCAs:                c.roots,
		SessionTicketsDisabled: true,
		ClientSessionCache:     nil,
	}
	for _, address := range addresses {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		attempt, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
		raw, err := c.dial(attempt, "tcp", address)
		if err != nil || raw == nil || attempt.Err() != nil {
			cancel()
			if raw != nil {
				_ = raw.Close()
			}
			if pErr := ctx.Err(); pErr != nil {
				return nil, nil, pErr
			}
			continue
		}
		var conn apsTLSConn
		if netproxy.EffectiveAppleTLSProfile() == netproxy.AppleTLSProfileStdlib {
			stdConn := tls.Client(raw, baseTLS.Clone())
			err = stdConn.HandshakeContext(attempt)
			conn = stdConn
		} else {
			var utlsConn net.Conn
			utlsConn, err = netproxy.DialAppleUTLS(attempt, raw, apsServerName, []string{apsALPN}, baseTLS)
			if err == nil {
				var ok bool
				conn, ok = utlsConn.(apsTLSConn)
				if !ok {
					_ = utlsConn.Close()
					err = ErrAPSConnection
				}
			}
		}
		cancel()
		if err == nil {
			return raw, conn, nil
		}
		_ = raw.Close()
		if pErr := ctx.Err(); pErr != nil {
			return nil, nil, pErr
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return nil, nil, ErrAPSConnection
}

func apsConnectCourier(creds *APSCredentials, conn net.Conn, send func(apsFrame) error, token []byte) ([]byte, error) {
	var nonce [17]byte
	binary.BigEndian.PutUint64(nonce[1:], uint64(time.Now().UnixMilli()))
	if _, err := rand.Read(nonce[9:]); err != nil {
		return nil, ErrAPSConnection
	}
	digest := sha1.Sum(nonce[:])
	signature, err := rsa.SignPKCS1v15(rand.Reader, creds.key, crypto.SHA1, digest[:])
	if err != nil {
		return nil, ErrAPSConnection
	}
	fields := []apsField{{2, []byte{1}}, {5, []byte{0, 0, 0, 65}}, {12, creds.certificate.Raw},
		{13, nonce[:]}, {14, append([]byte{1, 1}, signature...)}}
	if len(token) == 32 {
		fields = append(fields, apsField{1, token})
	}
	if err := send(apsFrame{apsConnect, fields}); err != nil {
		return nil, err
	}
	ack, err := readAPSFrame(conn)
	if err != nil || ack.command != apsConnectAck {
		return nil, ErrAPSConnection
	}
	status := ack.get(1)
	switch {
	case bytes.Equal(status, []byte{0}):
		// Connected successfully.
	case bytes.Equal(status, []byte{2}) || apsAckHasRedirectServer(ack):
		// APNs Courier 0x02 / redirect indicates transient server load or
		// server migration; treat as retryable connection failure instead of
		// poisoning healthy device credentials.
		return nil, ErrAPSConnection
	default:
		return nil, ErrAPSCredential
	}
	if fresh := ack.get(3); len(fresh) != 0 {
		if len(fresh) != 32 {
			return nil, ErrAPSConnection
		}
		token = fresh
	}
	if len(token) != 32 {
		return nil, ErrAPSConnection
	}
	return bytes.Clone(token), nil
}

func apsAckHasRedirectServer(ack apsFrame) bool {
	for _, field := range ack.fields {
		if field.id == 1 || field.id == 3 || len(field.value) == 0 {
			continue
		}
		if bytes.Contains(bytes.ToLower(field.value), []byte("push.apple.com")) {
			return true
		}
	}
	return false
}
