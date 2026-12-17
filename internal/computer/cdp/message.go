package cdp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// Message is one CDP message: a command, its response, or an event.
type Message struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *Error          `json:"error,omitempty"`
}

// Error is a CDP error response.
type Error struct {
	Code    int64  `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("cdp: %s (%d)", e.Message, e.Code) }

// The supervisor's own events and error (ADR 0053), beside Chrome's.
const (
	// EventBrowserStarted: a browser is running; its tabs are new.
	EventBrowserStarted = "Icaro.browserStarted"
	// EventBrowserExited: the browser exited ({"code": n}); commands in
	// flight get no answer, and the supervisor starts it again.
	EventBrowserExited = "Icaro.browserExited"
	// CodeBrowserDown answers a command sent while no browser runs.
	CodeBrowserDown = -32099
)

// Bounds on what a computer may send.
const (
	maxMethod    = 128
	maxSessionID = 128
	maxErrorText = 4096
)

// ErrMalformed is a message that is neither a response nor an event.
var ErrMalformed = errors.New("cdp: malformed message")

// IsResponse reports whether m answers a command.
func (m Message) IsResponse() bool { return m.ID > 0 }

// Decode parses one message read from a computer. It is either a
// response (a positive id, exactly one of result and error, no method) or
// an event (a method, params if any, no id). Params and results must be
// JSON objects; method names and session ids are short and plain.
func Decode(b []byte) (Message, error) {
	var m Message
	if err := json.Unmarshal(b, &m); err != nil {
		return Message{}, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	m.Params, m.Result = absentIfNull(m.Params), absentIfNull(m.Result)
	if err := m.check(); err != nil {
		return Message{}, err
	}
	return m, nil
}

func (m Message) check() error {
	if !validMethod(m.Method) && m.Method != "" {
		return fmt.Errorf("%w: method %.64q", ErrMalformed, m.Method)
	}
	if !plain(m.SessionID, maxSessionID) {
		return fmt.Errorf("%w: session id", ErrMalformed)
	}
	if !object(m.Params) || !object(m.Result) {
		return fmt.Errorf("%w: params and result must be objects", ErrMalformed)
	}
	switch {
	case m.ID < 0:
		return fmt.Errorf("%w: negative id", ErrMalformed)
	case m.ID > 0:
		if m.Method != "" || len(m.Params) > 0 || (len(m.Result) > 0) == (m.Error != nil) {
			return fmt.Errorf("%w: a response has an id and exactly one of result and error", ErrMalformed)
		}
		if m.Error != nil && len(m.Error.Message) > maxErrorText {
			return fmt.Errorf("%w: error text too long", ErrMalformed)
		}
	default:
		if m.Method == "" || len(m.Result) > 0 || m.Error != nil {
			return fmt.Errorf("%w: an event has a method and no id, result or error", ErrMalformed)
		}
	}
	return nil
}

// validMethod reports whether s is Domain.name: ASCII letters and digits,
// one dot, at most maxMethod bytes.
func validMethod(s string) bool {
	if s == "" || len(s) > maxMethod {
		return false
	}
	dot := bytes.IndexByte([]byte(s), '.')
	if dot <= 0 || dot == len(s)-1 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case i == dot:
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

// plain reports whether s is at most n letters, digits, '-' or '_'.
func plain(s string, n int) bool {
	if len(s) > n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// object reports whether raw is absent or a JSON object.
func object(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) == 0 || raw[0] == '{'
}

// absentIfNull treats an explicit null as an absent field.
func absentIfNull(raw json.RawMessage) json.RawMessage {
	if string(bytes.TrimSpace(raw)) == "null" {
		return nil
	}
	return raw
}
