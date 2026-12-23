package mail

import (
	"errors"
	"fmt"
	"io"
)

// HeaderLimitError identifies a complete message whose top-level header exceeds
// the parsing budget. It does not indicate a failed transport read.
type HeaderLimitError struct{ Limit int }

func (e *HeaderLimitError) Error() string {
	return fmt.Sprintf("top-level MIME header exceeds %d bytes", e.Limit)
}

type MIMEReadError struct{ Err error }

func (e *MIMEReadError) Error() string { return "read MIME stream: " + e.Err.Error() }
func (e *MIMEReadError) Unwrap() error { return e.Err }

type MIMEParseError struct{ Err error }

func (e *MIMEParseError) Error() string { return "parse MIME: " + e.Err.Error() }
func (e *MIMEParseError) Unwrap() error { return e.Err }

type boundedHeaderReader struct {
	reader   io.Reader
	limit    int
	count    int
	tail     [4]byte
	done     bool
	readErr  error
	limitErr error
}

func (r *boundedHeaderReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.limitErr != nil {
		return 0, r.limitErr
	}
	if !r.done {
		// At most three bytes can still belong to a split separator.
		p = p[:min(len(p), max(1, r.limit+4-r.count))]
	}
	n, err := r.reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		r.readErr = err
	}
	if !r.done {
		for i, b := range p[:n] {
			r.count++
			r.tail[0], r.tail[1], r.tail[2], r.tail[3] = r.tail[1], r.tail[2], r.tail[3], b
			separator := 0
			if r.count == 1 && b == '\n' {
				separator = 1
			} else if r.count == 2 && r.tail[2] == '\r' && r.tail[3] == '\n' {
				separator = 2
			} else if r.count >= 4 && r.tail == [4]byte{'\r', '\n', '\r', '\n'} {
				separator = 4
			} else if r.count >= 2 && r.tail[2] == '\n' && r.tail[3] == '\n' {
				separator = 2
			}
			if separator > 0 {
				if r.count-separator > r.limit {
					r.limitErr = &HeaderLimitError{r.limit}
					return i, r.limitErr
				}
				r.done = true
				break
			}
			if r.count > r.limit+3 {
				r.limitErr = &HeaderLimitError{r.limit}
				return i, r.limitErr
			}
		}
		if !r.done && errors.Is(err, io.EOF) && r.count > r.limit {
			r.limitErr = &HeaderLimitError{r.limit}
			return n, r.limitErr
		}
	}
	return n, err
}

func (r *boundedHeaderReader) parsingError(err error) error {
	if r.readErr != nil {
		return &MIMEReadError{r.readErr}
	}
	if r.limitErr != nil {
		return r.limitErr
	}
	return &MIMEParseError{err}
}

func isRecoverableMIMEError(err error) bool {
	var parseErr *MIMEParseError
	var headerErr *HeaderLimitError
	return errors.As(err, &parseErr) || errors.As(err, &headerErr)
}
