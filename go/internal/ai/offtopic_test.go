package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/store"
)

func newOfftopicGuardFixture(t *testing.T, config map[string]any, body string) (*store.DB, *Brain) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "offtopic-guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	plugins := map[string]any{
		"ai_auto_off": map[string]any{"enabled": true, "config": config},
	}
	rawPlugins, err := json.Marshal(plugins)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, plugins_json, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-1', 'auth', ?, ?, ?)",
		string(rawPlugins), now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, contact_name, platform, state) " +
		"VALUES ('c1', 'b1', 'contact-1', 'Khách', 'whatsapp', 'processing')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, attempt, created_at) "+
		"VALUES ('m1', 'c1', 'inbound', 'contact', 'text', ?, 1, ?)", body, now); err != nil {
		t.Fatal(err)
	}
	brain := &Brain{
		DB:       db,
		Features: features.New("../../.."),
		Gateway:  NewGateway(),
	}
	return db, brain
}

func offtopicCounter(t *testing.T, db *store.DB) int {
	t.Helper()
	count, err := db.Count("SELECT COALESCE(MAX(counter), 0) AS c FROM bot_feature_state " +
		"WHERE bot_id = 'b1' AND feature_code = 'ai_auto_off'")
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func TestOfftopicAIAllowsNormalMessage(t *testing.T) {
	db, brain := newOfftopicGuardFixture(t, map[string]any{"use_ai_classify": true},
		"I think 5 days, maybe 6 days")
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Write([]byte(`{"status":"completed","output_text":"NO"}`))
	}))
	defer server.Close()
	brain.Source = mockSource{
		providers: []Provider{{Priority: 1, Name: "API 1", BaseURL: server.URL, APIKey: "k", Model: "m"}},
		revision:  "rev",
	}
	result, err := brain.FeatureInbound(context.Background(), "b1", "c1", "m1")
	if err != nil {
		t.Fatal(err)
	}
	if result["block_ai"] == true {
		t.Fatalf("normal message blocked: %#v", result)
	}
	if calls != 1 {
		t.Fatalf("AI classifier calls = %d, want 1", calls)
	}
	if count := offtopicCounter(t, db); count != 0 {
		t.Fatalf("counter = %d, want 0", count)
	}
}

func TestOfftopicAIBlocksAfterThreshold(t *testing.T) {
	db, brain := newOfftopicGuardFixture(t, map[string]any{"use_ai_classify": true, "threshold": 3},
		"bóng đá tối nay")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"completed","output_text":"YES"}`))
	}))
	defer server.Close()
	brain.Source = mockSource{
		providers: []Provider{{Priority: 1, Name: "API 1", BaseURL: server.URL, APIKey: "k", Model: "m"}},
		revision:  "rev",
	}
	ctx := context.Background()
	for attempt := 1; attempt <= 2; attempt++ {
		result, err := brain.FeatureInbound(ctx, "b1", "c1", "m1")
		if err != nil {
			t.Fatal(err)
		}
		if result["block_ai"] == true {
			t.Fatalf("blocked at attempt %d", attempt)
		}
	}
	result, err := brain.FeatureInbound(ctx, "b1", "c1", "m1")
	if err != nil {
		t.Fatal(err)
	}
	if result["block_ai"] != true || result["reason"] != "ai_auto_off_threshold" {
		t.Fatalf("third result = %#v", result)
	}
	if count := offtopicCounter(t, db); count != 3 {
		t.Fatalf("counter = %d, want 3", count)
	}
}

type failingProviderSource struct{}

func (failingProviderSource) EnabledProviders() ([]Provider, string, error) {
	return nil, "", errors.New("provider unavailable")
}

func TestOfftopicAIFailureFailsOpen(t *testing.T) {
	db, brain := newOfftopicGuardFixture(t, map[string]any{"use_ai_classify": true}, "bóng đá tối nay")
	brain.Source = failingProviderSource{}
	result, err := brain.FeatureInbound(context.Background(), "b1", "c1", "m1")
	if err != nil {
		t.Fatal(err)
	}
	if result["block_ai"] == true {
		t.Fatalf("classifier failure blocked the message: %#v", result)
	}
	if count := offtopicCounter(t, db); count != 0 {
		t.Fatalf("counter = %d, want 0", count)
	}
}

func TestOfftopicUsesDeterministicWhenAIClassifyDisabled(t *testing.T) {
	db, brain := newOfftopicGuardFixture(t, map[string]any{"use_ai_classify": false}, "bóng đá tối nay")
	result, err := brain.FeatureInbound(context.Background(), "b1", "c1", "m1")
	if err != nil {
		t.Fatal(err)
	}
	if result["block_ai"] == true {
		t.Fatalf("single off-topic message blocked early: %#v", result)
	}
	if count := offtopicCounter(t, db); count != 1 {
		t.Fatalf("counter = %d, want 1", count)
	}
}

func TestOfftopicAIOwnsKeywordMatch(t *testing.T) {
	db, brain := newOfftopicGuardFixture(t, map[string]any{
		"use_ai_classify": true, "extra_words": "bóng đá",
	}, "bóng đá tối nay")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"completed","output_text":"NO"}`))
	}))
	defer server.Close()
	brain.Source = mockSource{
		providers: []Provider{{Priority: 1, Name: "API 1", BaseURL: server.URL, APIKey: "k", Model: "m"}},
		revision:  "rev",
	}
	result, err := brain.FeatureInbound(context.Background(), "b1", "c1", "m1")
	if err != nil {
		t.Fatal(err)
	}
	if result["block_ai"] == true {
		t.Fatalf("AI verdict was overridden by a keyword match: %#v", result)
	}
	if count := offtopicCounter(t, db); count != 0 {
		t.Fatalf("counter = %d, want 0", count)
	}
}

func TestOfftopicPromptIncludesContext(t *testing.T) {
	_, brain := newOfftopicGuardFixture(t, map[string]any{"use_ai_classify": true}, "To 4 for now")
	prompt := brain.offtopicPrompt("b1", "c1", "m1", "To 4 for now", nil)
	for _, want := range []string{"Sản phẩm/dịch vụ", "Tin mới nhất của khách", "To 4 for now"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

func newProfanityGuardFixture(t *testing.T) (*store.DB, *Brain) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "profanity-guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	plugins := map[string]any{
		"profanity_filter": map[string]any{
			"enabled": true,
			"config":  map[string]any{"threshold": 1, "window_minutes": 1440},
		},
	}
	rawPlugins, err := json.Marshal(plugins)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, plugins_json, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-1', 'auth', ?, ?, ?)",
		string(rawPlugins), now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, contact_name, platform, state) " +
		"VALUES ('c1', 'b1', 'contact-1', 'Khách', 'whatsapp', 'processing')"); err != nil {
		t.Fatal(err)
	}
	for _, message := range []struct{ id, body string }{
		{"m1", "do ngu that"},
		{"m2", "xin chao shop"},
	} {
		if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, attempt, created_at) "+
			"VALUES (?, 'c1', 'inbound', 'contact', 'text', ?, 1, ?)", message.id, message.body, now); err != nil {
			t.Fatal(err)
		}
	}
	brain := &Brain{
		DB:       db,
		Features: features.New("../../.."),
		Gateway:  NewGateway(),
	}
	return db, brain
}

func TestProfanityBlockPersistsForCleanMessages(t *testing.T) {
	db, brain := newProfanityGuardFixture(t)
	ctx := context.Background()
	first, err := brain.FeatureInbound(ctx, "b1", "c1", "m1")
	if err != nil {
		t.Fatal(err)
	}
	if first["block_ai"] != true {
		t.Fatalf("profanity message was not blocked: %#v", first)
	}
	second, err := brain.FeatureInbound(ctx, "b1", "c1", "m2")
	if err != nil {
		t.Fatal(err)
	}
	if second["block_ai"] != true || second["reason"] != "profanity_filter_blocked" {
		t.Fatalf("clean follow-up = %#v, want profanity_filter_blocked", second)
	}
	blocked, err := db.FeatureStateBlocked("b1", "contact-1", "profanity_filter")
	if err != nil {
		t.Fatal(err)
	}
	if !blocked {
		t.Fatal("profanity_filter block row is missing")
	}
}

func TestParseOfftopicVerdict(t *testing.T) {
	cases := map[string]bool{
		"YES":         true,
		"yes.":        true,
		" NO ":        false,
		"No":          false,
		"YES and NO":  false,
		"":            false,
		"maybe later": false,
	}
	for input, want := range cases {
		if got := parseOfftopicVerdict(input); got != want {
			t.Fatalf("parseOfftopicVerdict(%q) = %v, want %v", input, got, want)
		}
	}
}
