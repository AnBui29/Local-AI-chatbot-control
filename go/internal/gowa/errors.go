package gowa

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ErrDeviceNotFound reports that GOWA answered 404 for a /devices/{id} call,
// i.e. the device slot backing this bot instance does not exist (anymore).
// Callers usually react by recreating it with EnsureDevice.
var ErrDeviceNotFound = errors.New("gowa: device not found")

// Error is a non-success answer from GOWA: either an HTTP status >= 400 or a
// JSON envelope whose code is not SUCCESS. Status is the HTTP status when the
// transport failed, otherwise the status carried by the envelope (falling back
// to the HTTP status when the envelope omits it). Code is GOWA's machine code
// such as BAD_REQUEST or INTERNAL_SERVER_ERROR.
type Error struct {
	Status  int
	Code    string
	Message string
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e == nil {
		return "gowa: <nil>"
	}
	message := strings.TrimSpace(e.Message)
	if message == "" {
		message = http.StatusText(e.Status)
	}
	if message == "" {
		message = "request failed"
	}
	switch {
	case e.Code != "" && e.Status != 0:
		return fmt.Sprintf("gowa: %s (%s, HTTP %d)", message, e.Code, e.Status)
	case e.Code != "":
		return fmt.Sprintf("gowa: %s (%s)", message, e.Code)
	case e.Status != 0:
		return fmt.Sprintf("gowa: %s (HTTP %d)", message, e.Status)
	default:
		return "gowa: " + message
	}
}

// deviceAlreadyExists reports whether err is GOWA's "this device slot is
// already there" answer to POST /devices.
func deviceAlreadyExists(err *Error) bool {
	if err == nil {
		return false
	}
	if err.Status != http.StatusBadRequest && err.Status != http.StatusConflict {
		return false
	}
	code := strings.ToLower(err.Code)
	message := strings.ToLower(err.Message)
	return strings.Contains(code, "exist") || strings.Contains(message, "exist")
}
