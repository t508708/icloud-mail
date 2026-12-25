package publicimap

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"

	"icloud-api/internal/secure"
)

// Service owns the implicit-TLS listener and all public IMAP sessions.
// Listen is separate from Serve so startup can fail synchronously before the
// HTTP health endpoint begins accepting traffic.
type Service struct {
	address string
	server  *imapserver.Server
	tls     *tls.Config

	mu                  sync.Mutex
	listener            net.Listener
	started             bool
	closeErr            error
	close               sync.Once
	cancel              context.CancelFunc
	ready               atomic.Bool
	mailboxChanges      func(int64) (<-chan struct{}, time.Duration)
	aliasMailboxChanges func(int64) (<-chan struct{}, time.Duration)
	connections         *connectionBudget
	demand              demandLimiter
}

func NewService(repo Repository, cipher *secure.Cipher, tlsConfig *tls.Config, logger imapserver.Logger) (*Service, error) {
	if repo == nil {
		return nil, errors.New("IMAPS repository is required")
	}
	if cipher == nil {
		return nil, errors.New("IMAPS credential cipher is required")
	}
	if tlsConfig == nil || (len(tlsConfig.Certificates) == 0 && tlsConfig.GetCertificate == nil) {
		return nil, errors.New("IMAPS TLS configuration is required")
	}
	ctx, cancel := context.WithCancel(context.Background())
	service := &Service{tls: tlsConfig.Clone(), connections: newConnectionBudget(512, 32), cancel: cancel}
	authFailures := newAuthFailures(4096)
	service.server = imapserver.New(&imapserver.Options{
		NewSession: func(conn *imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			// Serve runs this callback per connection, off the accept loop. Keep
			// *tls.Conn visible to go-imap so it permits LOGIN and SASL.
			transport := conn.NetConn().(*tls.Conn)
			if err := transport.HandshakeContext(ctx); err != nil {
				return nil, nil, err
			}
			if err := transport.SetDeadline(time.Time{}); err != nil {
				return nil, nil, err
			}
			session := newSession(ctx, repo, cipher)
			session.transport = transport.NetConn().(*budgetConn)
			session.bye = conn.Bye
			session.wake = func(id int64) { service.demand.wake(ctx, id) }
			session.mailboxChanges = func(accountID int64) (<-chan struct{}, time.Duration) {
				service.mu.Lock()
				changes := service.mailboxChanges
				service.mu.Unlock()
				if changes == nil {
					return nil, 0
				}
				return changes(accountID)
			}
			session.aliasMailboxChanges = func(aliasID int64) (<-chan struct{}, time.Duration) {
				service.mu.Lock()
				changes := service.aliasMailboxChanges
				service.mu.Unlock()
				if changes == nil {
					return nil, 0
				}
				return changes(aliasID)
			}
			host := session.transport.host
			if host != "" {
				session.authCheck = func(address string) bool {
					return authFailures.allowed(host, address, time.Now())
				}
				session.authFailure = func(address string) {
					authFailures.record(host, address, time.Now())
				}
				session.authSuccess = func(address string) {
					authFailures.reset(host, address)
				}
			}
			return session, nil, nil
		},
		Caps:   imap.CapSet{imap.CapIMAP4rev1: {}},
		Logger: logger,
	})
	return service, nil
}

func (s *Service) Listen(address string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil || s.started {
		return errors.New("IMAPS service has already been started")
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen for IMAPS: %w", err)
	}
	s.listener = tls.NewListener(&budgetListener{Listener: listener, budget: s.connections}, s.tls)
	s.address = listener.Addr().String()
	s.ready.Store(true)
	return nil
}

func (s *Service) SetMailboxChanges(changes func(int64) (<-chan struct{}, time.Duration)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mailboxChanges = changes
}

func (s *Service) SetAliasMailboxChanges(changes func(int64) (<-chan struct{}, time.Duration)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.aliasMailboxChanges = changes
}

func (s *Service) SetAliasDemandSync(syncAlias func(context.Context, int64) error) {
	s.demand.mu.Lock()
	defer s.demand.mu.Unlock()
	s.demand.syncAlias = syncAlias
}

func (s *Service) Serve() error {
	s.mu.Lock()
	if s.listener == nil {
		s.mu.Unlock()
		return errors.New("IMAPS listener is not initialized")
	}
	if s.started {
		s.mu.Unlock()
		return errors.New("IMAPS service has already been served")
	}
	s.started = true
	listener := s.listener
	s.mu.Unlock()

	err := s.server.Serve(listener)
	s.ready.Store(false)
	return err
}

func (s *Service) Address() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.address
}

func (s *Service) Ready() bool { return s != nil && s.ready.Load() }

func (s *Service) Close() error {
	if s == nil {
		return nil
	}
	s.close.Do(func() {
		s.cancel()
		s.ready.Store(false)
		s.mu.Lock()
		listener := s.listener
		s.mu.Unlock()
		if listener != nil {
			if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				s.closeErr = errors.Join(s.closeErr, err)
			}
		}
		if err := s.server.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			s.closeErr = errors.Join(s.closeErr, err)
		}
	})
	return s.closeErr
}
