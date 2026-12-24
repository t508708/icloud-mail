// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import "fmt"

const (
	RequestBlobBytes      = 338
	StampBytes            = 517
	SessionScrambleTarget = 0x17c // 380; rngPad length = 0x17c - len(sessionBin)
	CertChunkBytes        = 0x4f  // 79
	Body576Offset         = 2
	Body576Bytes          = 0x240 // 576
	MACAddressBytes       = 6
	OABSMagic             = "OABS"
	OABSProtocolVersion   = int64(1640)
)

// Error represents a safe, structured nacpure error containing only a fixed
// error code and non-sensitive diagnostic detail.
type Error struct {
	Code   string
	Detail string
}

func (e *Error) Error() string {
	if e.Detail == "" {
		return e.Code
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Detail)
}

func newError(code, detail string) error {
	return &Error{Code: code, Detail: detail}
}
