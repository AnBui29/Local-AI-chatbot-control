// Package zalobot talks to the official Zalo Bot Platform HTTP API.
//
// The token is part of the URL path (bot<TOKEN>/method); the API is HTTPS-only.
// This package is shared by the Control Plane (token verification) and the
// worker (getUpdates long polling and sendMessage).
package zalobot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const DefaultBaseURL = "https://bot-api.zaloplatforms.com/bot"

// Client is bound to one bot token.
type Client struct {
	Token   string
	BaseURL string
	HTTP    *http.Client
}

func New(token string) *Client {
	return &Client{
		Token:   strings.TrimSpace(token),
		BaseURL: DefaultBaseURL,
		HTTP:    &http.Client{Timeout: 60 * time.Second},
	}
}

// APIError is returned for a transport or Bot API failure.
type APIError struct {
	HTTPStatus  int
	Code        int
	Description string
}

func (e *APIError) Error() string {
	if e.Description != "" {
		return e.Description
	}
	if e.Code != 0 {
		return fmt.Sprintf("zalo bot api error %d", e.Code)
	}
	return fmt.Sprintf("zalo bot api HTTP %d", e.HTTPStatus)
}

// redactedError keeps the original error for errors.Is/As while exposing a
// message with the bot token removed. Transport errors from net/http include
// the request URL, and the token is part of that URL.
type redactedError struct {
	err     error
	message string
}

func (e *redactedError) Error() string { return e.message }
func (e *redactedError) Unwrap() error { return e.err }

func (c *Client) redact(value string) string {
	token := strings.TrimSpace(c.Token)
	if token == "" {
		return value
	}
	return strings.ReplaceAll(value, token, "[redacted]")
}

func (c *Client) redactError(err error) error {
	if err == nil {
		return nil
	}
	if apiErr, ok := err.(*APIError); ok {
		clone := *apiErr
		clone.Description = c.redact(apiErr.Description)
		return &clone
	}
	return &redactedError{err: err, message: c.redact(err.Error())}
}

// IsTimeout reports the long-poll timeout the API answers with when no update
// arrived during the requested window. It is not a failure.
func IsTimeout(err error) bool {
	apiErr, ok := err.(*APIError)
	return ok && (apiErr.Code == 408 || apiErr.HTTPStatus == http.StatusRequestTimeout)
}

type envelope struct {
	OK          bool           `json:"ok"`
	Result      map[string]any `json:"result"`
	ErrorCode   int            `json:"error_code"`
	Description string         `json:"description"`
}

func (c *Client) endpoint(method string) string {
	base := strings.TrimRight(c.BaseURL, "/")
	return base + c.Token + "/" + method
}

func (c *Client) post(ctx context.Context, method string, payload any) (map[string]any, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(method), body)
	if err != nil {
		return nil, c.redactError(err)
	}
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, c.redactError(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, c.redactError(err)
	}
	var decoded envelope
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, &APIError{HTTPStatus: response.StatusCode, Description: c.redact(strings.TrimSpace(string(raw)))}
		}
	}
	if response.StatusCode >= 400 || !decoded.OK {
		description := c.redact(strings.TrimSpace(decoded.Description))
		if description == "" {
			description = fmt.Sprintf("Zalo Bot API trả về HTTP %d", response.StatusCode)
		}
		return nil, &APIError{
			HTTPStatus:  response.StatusCode,
			Code:        decoded.ErrorCode,
			Description: description,
		}
	}
	if decoded.Result == nil {
		decoded.Result = map[string]any{}
	}
	return decoded.Result, nil
}

// BotInfo is the result of getMe.
type BotInfo struct {
	ID           string
	AccountName  string
	AccountType  string
	CanJoinGroup bool
}

func (c *Client) GetMe(ctx context.Context) (BotInfo, error) {
	result, err := c.post(ctx, "getMe", map[string]any{})
	if err != nil {
		return BotInfo{}, err
	}
	return BotInfo{
		ID:           strings.TrimSpace(asString(result["id"])),
		AccountName:  strings.TrimSpace(asString(result["account_name"])),
		AccountType:  strings.TrimSpace(asString(result["account_type"])),
		CanJoinGroup: asBool(result["can_join_groups"]),
	}, nil
}

// GetUpdates long-polls for one event. A 408 response means no new event.
func (c *Client) GetUpdates(ctx context.Context, timeoutSeconds int) (map[string]any, error) {
	if timeoutSeconds <= 0 {
		timeoutSeconds = 30
	}
	return c.post(ctx, "getUpdates", map[string]any{"timeout": strconv.Itoa(timeoutSeconds)})
}

// SendMessage sends plain text and returns the platform message id.
func (c *Client) SendMessage(ctx context.Context, chatID, text string) (string, error) {
	result, err := c.post(ctx, "sendMessage", map[string]any{
		"chat_id": chatID,
		"text":    text,
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(asString(result["message_id"])), nil
}

func asString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case json.Number:
		return typed.String()
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case nil:
		return ""
	default:
		return fmt.Sprint(typed)
	}
}

func asBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return typed == "1" || strings.EqualFold(typed, "true")
	case float64:
		return typed != 0
	}
	return false
}
