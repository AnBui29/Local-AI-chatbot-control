package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
)

// responseRecorder remembers the status code and forwards Flush so SSE works.
type responseRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *responseRecorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	r.status = code
	r.wroteHeader = true
	r.ResponseWriter.WriteHeader(code)
}

func (r *responseRecorder) Write(data []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(data)
}

// Flush exposes streaming to the SSE handler.
func (r *responseRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Unwrap lets http.ResponseController reach the original writer.
func (r *responseRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// writeJSON writes one JSON document without HTML escaping.
func writeJSON(w http.ResponseWriter, status int, payload any) {
	raw, err := jsonx.Marshal(payload)
	if err != nil {
		raw = []byte(`{"error":{"code":"INTERNAL_ERROR","message":"Lỗi không xác định.","detail":{},"retryable":true}}`)
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// writeError writes the error envelope from errors.py.
func writeError(w http.ResponseWriter, err *apierr.Error) {
	status := err.Spec.HTTP
	if status <= 0 {
		status = http.StatusInternalServerError
	}
	writeJSON(w, status, err.Body())
}

// writeCodeError is the small helper auth.py uses for ad-hoc codes.
func writeCodeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"code":      code,
			"message":   message,
			"detail":    map[string]any{},
			"retryable": false,
		},
	})
}

// --- Ctx helpers ----------------------------------------------------------

// JSON writes a success response.
func (c *Ctx) JSON(status int, payload any) { writeJSON(c.W, status, payload) }

// Fail raises a registered API error.
func (c *Ctx) Fail(code string, detail map[string]any) *apierr.Error {
	return apierr.Raise(code, detail)
}

// Param returns a path wildcard.
func (c *Ctx) Param(name string) string { return c.R.PathValue(name) }

// Query returns a query-string value.
func (c *Ctx) Query(name string) string { return c.R.URL.Query().Get(name) }

// HasQuery reports whether the parameter is present at all.
func (c *Ctx) HasQuery(name string) bool {
	_, ok := c.R.URL.Query()[name]
	return ok
}

// Body decodes a JSON object body; malformed or missing bodies are empty.
func (c *Ctx) Body() map[string]any {
	if c.bodyParsed {
		return c.body
	}
	c.bodyParsed = true
	c.body = map[string]any{}
	raw, err := io.ReadAll(io.LimitReader(c.R.Body, 2<<20))
	if err != nil || len(raw) == 0 {
		return c.body
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded == nil {
		return c.body
	}
	c.body = decoded
	return c.body
}

// Limit mirrors api._limit: default 50, clamped to 1..200.
func (c *Ctx) Limit() int {
	value, err := strconv.Atoi(c.Query("limit"))
	if err != nil {
		value = 50
	}
	if value < 1 {
		value = 1
	}
	if value > 200 {
		value = 200
	}
	return value
}

// IsAdmin reports whether the session user is an administrator.
func (c *Ctx) IsAdmin() bool { return asString(c.User["role"]) == "admin" }

// IsSystemContact reports whether a chat id is a platform notification.
func (c *Ctx) now() string { return jsonx.Now() }
