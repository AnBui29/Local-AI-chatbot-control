// Package graphclient is the shared Meta Graph API client. The worker, webhook
// and API layers all talk to graph.facebook.com; this package owns the base
// URL, the common timeout, and the access_token/appsecret_proof handling so a
// token fix lives in one place.
package graphclient

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// GraphBase is the Meta Graph API base the Control Plane targets.
const GraphBase = "https://graph.facebook.com/v23.0"

// Client is the shared HTTP client for Graph calls. Connection pooling survives
// across call sites instead of every caller opening its own http.Client.
var Client = &http.Client{Timeout: 8 * time.Second}

// Error is a Graph API failure. Code/Subcode carry the error envelope values so
// callers can tell a dead token (190/102/463) from a transient failure.
type Error struct {
	Status  int
	Code    int
	Subcode int
	Message string
}

func (e *Error) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("Facebook Graph (code=%d, HTTP %d): %s", e.Code, e.Status, e.Message)
	}
	return fmt.Sprintf("Facebook Graph HTTP %d", e.Status)
}

// Proof returns Meta's appsecret_proof for a token and app secret.
func Proof(secret, token string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

// Get performs a Graph GET and returns the decoded JSON object. access_token is
// always added; appsecret_proof is added when secret is non-empty. A non-2xx
// response or a top-level error envelope returns *Error; transport failures
// return a plain error.
func Get(ctx context.Context, token, secret, path string, params url.Values) (map[string]any, error) {
	if params == nil {
		params = url.Values{}
	}
	params.Set("access_token", token)
	if secret != "" {
		params.Set("appsecret_proof", Proof(secret, token))
	}
	endpoint := GraphBase + "/" + strings.TrimPrefix(path, "/")
	if query := params.Encode(); query != "" {
		endpoint += "?" + query
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	response, err := Client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	var data map[string]any
	_ = json.Unmarshal(body, &data)
	if response.StatusCode >= 400 || data["error"] != nil {
		graphErr := &Error{Status: response.StatusCode}
		if raw, ok := data["error"].(map[string]any); ok {
			graphErr.Code = asInt(raw["code"])
			graphErr.Subcode = asInt(raw["error_subcode"])
			graphErr.Message = strings.TrimSpace(asString(raw["message"]))
		}
		return nil, graphErr
	}
	return data, nil
}

func asString(value any) string {
	if typed, ok := value.(string); ok {
		return typed
	}
	return fmt.Sprintf("%v", value)
}

func asInt(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	case json.Number:
		if n, err := typed.Int64(); err == nil {
			return int(n)
		}
	}
	return 0
}
