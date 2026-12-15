// Package proto defines the wire format spoken between the unprivileged tiers
// and panel-brokerd. It is deliberately tiny: a 4-byte big-endian length prefix
// followed by one JSON object, request and response strictly alternating on a
// connection.
//
// Nothing here depends on anything outside the standard library, because both
// ends of this protocol must be auditable in isolation.
package proto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// MaxFrame caps a single message. Privileged verbs take small, structured
// arguments; anything larger is a bug or an attack.
const MaxFrame = 1 << 20 // 1 MiB

// Error codes returned by the broker.
const (
	CodeNoVerb    = "ENOVERB"    // verb is not in the allowlist
	CodeDenied    = "EDENIED"    // caller may not invoke this verb
	CodeBadArgs   = "EBADARGS"   // arguments failed validation
	CodeFailed    = "EFAILED"    // verb ran and reported failure
	CodeInternal  = "EINTERNAL"  // broker fault
	CodeUnavail   = "EUNAVAIL"   // broker not reachable
	CodeTooLarge  = "ETOOLARGE"  // frame exceeded MaxFrame
	CodeMalformed = "EMALFORMED" // frame was not valid JSON
	// CodeNotEnabled: the verb exists and the caller may call it, but its
	// module is disabled on this device (1.92.0).
	CodeNotEnabled = "ENOTENABLED"
)

// Actor identifies the human and request behind a privileged call. The broker
// records it verbatim in its own audit log.
type Actor struct {
	User       string `json:"user"`
	UserID     int64  `json:"user_id"`
	SessionID  string `json:"session_id,omitempty"`
	RemoteAddr string `json:"remote_addr,omitempty"`
	RequestID  string `json:"request_id,omitempty"`
}

// Request asks the broker to run one verb.
type Request struct {
	ID    string          `json:"id"`
	Verb  string          `json:"verb"`
	Args  json.RawMessage `json:"args,omitempty"`
	Actor Actor           `json:"actor"`
}

// Error is a structured failure.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Errorf builds a coded error.
func Errorf(code, format string, a ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, a...)}
}

// Response is what comes back.
type Response struct {
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

var ErrFrameTooLarge = errors.New("proto: frame exceeds maximum size")

// WriteFrame emits one length-prefixed JSON message.
func WriteFrame(w io.Writer, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(body) > MaxFrame {
		return ErrFrameTooLarge
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(body)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(body)
	return err
}

// ReadFrame reads one length-prefixed JSON message into v.
func ReadFrame(r io.Reader, v any) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > MaxFrame {
		return ErrFrameTooLarge
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return err
	}
	return json.Unmarshal(body, v)
}
