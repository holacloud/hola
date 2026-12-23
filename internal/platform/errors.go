package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// Error is the normalised error of every platform call and of the CLI
// itself: a stable machine readable code, a human message and an optional
// hint with the next step to take.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	// Status is the HTTP status of the platform response (0 when the error
	// did not come from a response).
	Status int `json:"status,omitempty"`
	// Service and Request identify the call that failed, when there is one.
	Service string `json:"service,omitempty"`
	Request string `json:"request,omitempty"`
}

func (e *Error) Error() string {
	s := e.Message
	if e.Request != "" {
		s = e.Request + ": " + s
	}
	return s
}

// Errorf builds a CLI error with code and message.
func Errorf(code, hint, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Hint: hint}
}

// AsError converts any error into an *Error (code "error" when unknown).
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Code: "error", Message: err.Error()}
}

// IsStatus reports whether err is a platform error with one of the statuses.
func IsStatus(err error, statuses ...int) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	for _, s := range statuses {
		if e.Status == s {
			return true
		}
	}
	return false
}

var nonCode = regexp.MustCompile(`[^a-z0-9]+`)

// codeFromName turns names like "UnknownHost" or "Not found" into
// snake_case codes ("unknown_host", "not_found").
func codeFromName(name string) string {
	var b strings.Builder
	for i, r := range name {
		if r >= 'A' && r <= 'Z' {
			if i > 0 && name[i-1] >= 'a' && name[i-1] <= 'z' {
				b.WriteByte('_')
			}
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return strings.Trim(nonCode.ReplaceAllString(b.String(), "_"), "_")
}

func codeFromStatus(status int) string {
	switch {
	case status == http.StatusBadRequest:
		return "bad_request"
	case status == http.StatusUnauthorized:
		return "unauthenticated"
	case status == http.StatusForbidden:
		return "forbidden"
	case status == http.StatusNotFound:
		return "not_found"
	case status == http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case status == http.StatusConflict:
		return "conflict"
	case status == http.StatusTooManyRequests:
		return "rate_limited"
	case status >= 500:
		return "server_error"
	}
	return fmt.Sprintf("http_%d", status)
}

func hintFromStatus(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "check the API key: run `hola login` or set HOLA_API_KEY and HOLA_API_SECRET"
	case http.StatusForbidden:
		return "the API key can not do this: use a key of the project owner (environment project_id)"
	}
	return ""
}

// ParseError normalises an error response of any hola.cloud service:
//   - holaidentity: {"code","message","hint","docs_url"}
//   - box/glue style: {"error":{"name"|"message","description"}}
//   - lambdas style: {"error":"text"}
//   - anything else: the body as text
func ParseError(status int, body []byte) *Error {
	e := &Error{Status: status}
	text := strings.TrimSpace(string(body))

	var flat struct {
		Code    string          `json:"code"`
		Message string          `json:"message"`
		Hint    string          `json:"hint"`
		DocsURL string          `json:"docs_url"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &flat) == nil {
		switch {
		case flat.Code != "" && flat.Message != "":
			e.Code, e.Message, e.Hint = flat.Code, flat.Message, flat.Hint
			if e.Hint == "" && flat.DocsURL != "" {
				e.Hint = "see " + flat.DocsURL
			}
		case len(flat.Error) > 0:
			var s string
			var obj struct {
				Name        string `json:"name"`
				Code        string `json:"code"`
				Message     string `json:"message"`
				Description string `json:"description"`
				Hint        string `json:"hint"`
				DocsURL     string `json:"docs_url"`
			}
			if json.Unmarshal(flat.Error, &s) == nil {
				e.Message = s
			} else if json.Unmarshal(flat.Error, &obj) == nil {
				e.Message = obj.Message
				e.Hint = obj.Hint
				if e.Hint == "" && obj.DocsURL != "" {
					e.Hint = "see " + obj.DocsURL
				}
				switch {
				case obj.Code != "":
					e.Code = obj.Code
				case obj.Name != "":
					e.Code = codeFromName(obj.Name)
				}
				if obj.Description != "" && obj.Description != "Unexpected error" && e.Hint == "" {
					if e.Message == "" {
						e.Message = obj.Description
					} else if obj.Description != e.Message {
						e.Message += " (" + obj.Description + ")"
					}
				}
			}
		case flat.Message != "":
			e.Message = flat.Message
		}
	}
	if e.Message == "" {
		e.Message = text
	}
	if len(e.Message) > 500 {
		e.Message = e.Message[:500] + "..."
	}
	if e.Message == "" {
		e.Message = http.StatusText(status)
	}
	if e.Code == "" {
		e.Code = codeFromStatus(status)
	}
	if e.Hint == "" {
		e.Hint = hintFromStatus(status)
	}
	return e
}
