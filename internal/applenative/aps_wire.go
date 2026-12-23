package applenative

import (
	"encoding/binary"
	"errors"
	"io"
)

const (
	apsConnect    = 7
	apsConnectAck = 8
	apsFilter     = 9
	apsPush       = 10
	apsPushAck    = 11
	apsKeepAlive  = 12
	apsWindow     = 20
	maxAPSFrame   = 1 << 20
)

var errAPSFrame = errors.New("invalid APS frame")

type apsField struct {
	id    byte
	value []byte
}

type apsFrame struct {
	command byte
	fields  []apsField
}

func (f apsFrame) get(id byte) []byte {
	for _, field := range f.fields {
		if field.id == id {
			return field.value
		}
	}
	return nil
}

func writeAPSFrame(w io.Writer, f apsFrame) error {
	size := 0
	for _, field := range f.fields {
		size += 3 + len(field.value)
		if len(field.value) > 65535 || size > maxAPSFrame {
			return errAPSFrame
		}
	}
	body := make([]byte, 5, 5+size)
	defer clear(body[:cap(body)])
	body[0] = f.command
	binary.BigEndian.PutUint32(body[1:], uint32(size))
	for _, field := range f.fields {
		body = append(body, field.id, byte(len(field.value)>>8), byte(len(field.value)))
		body = append(body, field.value...)
	}
	n, err := w.Write(body)
	if err == nil && n != len(body) {
		return io.ErrShortWrite
	}
	return err
}

func readAPSFrame(r io.Reader) (apsFrame, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return apsFrame{}, err
	}
	size := binary.BigEndian.Uint32(header[1:])
	if size > maxAPSFrame {
		return apsFrame{}, errAPSFrame
	}
	data := make([]byte, int(size))
	if _, err := io.ReadFull(r, data); err != nil {
		return apsFrame{}, err
	}
	frame := apsFrame{command: header[0]}
	for len(data) != 0 {
		if len(data) < 3 {
			return apsFrame{}, errAPSFrame
		}
		length := int(binary.BigEndian.Uint16(data[1:]))
		if length > len(data)-3 {
			return apsFrame{}, errAPSFrame
		}
		frame.fields = append(frame.fields, apsField{data[0], data[3 : length+3]})
		data = data[length+3:]
	}
	return frame, nil
}

type APSNotice struct {
	Command           int    `json:"cmd"`
	Transaction       string `json:"txnid"`
	Previous          string `json:"prevtxnid"`
	ADSID             string `json:"adsid"`
	CircleTransaction string `json:"atxnid"`
	CircleStep        int    `json:"step"`
	CircleErrorCode   *int   `json:"ec,omitempty"`
	PAKE              string `json:"pake"`
	IDMSData          string `json:"idmsdata"`
}
