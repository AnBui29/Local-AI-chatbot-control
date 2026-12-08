package zalobot

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientGetMeSendMessageAndTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": map[string]any{
					"id": "bot-1", "account_name": "bot.demo", "account_type": "BASIC",
					"can_join_groups": false,
				},
			})
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			w.WriteHeader(http.StatusRequestTimeout)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": false, "error_code": 408, "description": "Request timeout",
			})
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode sendMessage: %v", err)
			}
			if body["chat_id"] != "chat-9" || body["text"] != "Xin chào" {
				t.Errorf("sendMessage payload = %v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "result": map[string]any{"message_id": "m-1"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := New("123:secret")
	client.BaseURL = server.URL + "/bot"
	client.HTTP = &http.Client{Timeout: 5 * time.Second}
	ctx := context.Background()

	info, err := client.GetMe(ctx)
	if err != nil || info.ID != "bot-1" || info.AccountName != "bot.demo" || info.CanJoinGroup {
		t.Fatalf("GetMe = %#v, %v", info, err)
	}
	id, err := client.SendMessage(ctx, "chat-9", "Xin chào")
	if err != nil || id != "m-1" {
		t.Fatalf("SendMessage = %q, %v", id, err)
	}
	_, err = client.GetUpdates(ctx, 1)
	if err == nil || !IsTimeout(err) {
		t.Fatalf("GetUpdates timeout error = %v, want IsTimeout", err)
	}
}

func TestClientAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": false, "error_code": 401, "description": "Unauthorized",
		})
	}))
	defer server.Close()
	client := New("bad:token")
	client.BaseURL = server.URL + "/bot"
	client.HTTP = &http.Client{Timeout: 5 * time.Second}
	_, err := client.GetMe(context.Background())
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.Code != 401 || apiErr.Description != "Unauthorized" {
		t.Fatalf("error = %#v", err)
	}
	if IsTimeout(err) {
		t.Fatal("401 must not be a timeout")
	}
}

func TestClientTransportErrorRedactsToken(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()

	token := "123456:transport-secret"
	client := New(token)
	client.BaseURL = "http://" + address + "/bot"
	client.HTTP = &http.Client{Timeout: 2 * time.Second}
	_, err = client.GetMe(context.Background())
	if err == nil {
		t.Fatal("transport error = nil")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaks token: %v", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("error was not redacted: %v", err)
	}
}
