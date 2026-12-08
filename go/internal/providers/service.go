// Package providers owns the AI provider registry: the non-secret
// ai_providers.json, the DPAPI-protected key store, the mirrored providers
// table and the single-provider test.
//
// Provider calls themselves live in the Python AI service in the first Go
// release (plan section 5); this package only owns state and the HTTP surface.
package providers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/ai"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

const (
	DefaultModel   = "gpt-5.6-luna"
	MaxSlots       = 5
	BuiltinSlot    = 4
	ConfigVersion  = 2
	secretsFile    = ".ai_providers.dpapi.json"
	configFileName = "ai_providers.json"
)

var slotNames = map[int]string{1: "API 1", 2: "API 2", 3: "API 3", 4: "OpenAI hiện có"}

// Service is the provider registry.
type Service struct {
	root       string
	db         *store.DB
	gateway    *ai.Gateway
	configPath string
	secrets    *secrets.Store
	mu         sync.Mutex
}

func New(botRoot string, db *store.DB) *Service {
	return &Service{
		root:       botRoot,
		db:         db,
		gateway:    ai.NewGateway(),
		configPath: filepath.Join(botRoot, configFileName),
		secrets:    secrets.New(botRoot),
	}
}

// ProviderIDFor maps a slot to its stable public id.
func ProviderIDFor(slot int) string {
	if slot == BuiltinSlot {
		return "p_openai"
	}
	return fmt.Sprintf("p_api%d", slot)
}

// SlotForID is the inverse of ProviderIDFor.
func SlotForID(providerID string) (int, bool) {
	if providerID == "p_openai" {
		return BuiltinSlot, true
	}
	if !strings.HasPrefix(providerID, "p_api") {
		return 0, false
	}
	slot, err := strconv.Atoi(strings.TrimPrefix(providerID, "p_api"))
	if err != nil || slot < 1 || slot > MaxSlots {
		return 0, false
	}
	return slot, true
}

// --- config file ----------------------------------------------------------

// Config is the on-disk shape of ai_providers.json.
type Config struct {
	Version   int              `json:"version"`
	Model     string           `json:"model"`
	Providers []map[string]any `json:"providers"`
	Assist    map[string]any   `json:"assist,omitempty"`
}

func (s *Service) LoadConfig() Config {
	config := Config{Version: ConfigVersion, Model: DefaultModel, Providers: []map[string]any{}}
	raw, err := os.ReadFile(s.configPath)
	if err == nil {
		_ = json.Unmarshal(raw, &config)
	}
	if config.Model == "" {
		config.Model = DefaultModel
	}
	if config.Providers == nil {
		config.Providers = []map[string]any{}
	}
	return config
}

func (s *Service) SaveConfig(config Config) error {
	payload := map[string]any{
		"version":   ConfigVersion,
		"model":     config.Model,
		"providers": config.Providers,
	}
	if len(config.Assist) > 0 {
		payload["assist"] = config.Assist
	}
	return s.writeJSON(s.configPath, payload)
}

func (s *Service) writeJSON(path string, payload any) error {
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func (s *Service) configRevision() string {
	info, err := os.Stat(s.configPath)
	if err != nil {
		return "missing"
	}
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
}

// --- secret store ---------------------------------------------------------

func (s *Service) readSecrets() map[string]any {
	out := map[string]any{}
	raw, err := os.ReadFile(filepath.Join(s.root, secretsFile))
	if err != nil {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}

func (s *Service) writeSecrets(data map[string]any) error {
	return s.writeJSON(filepath.Join(s.root, secretsFile), data)
}

func (s *Service) SaveKey(slot int, apiKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data := s.readSecrets()
	key := fmt.Sprintf("provider_%d", slot)
	value := strings.TrimSpace(apiKey)
	if value == "" {
		delete(data, key)
	} else {
		encoded, err := secrets.Protect(value)
		if err != nil {
			return err
		}
		data[key] = encoded
	}
	return s.writeSecrets(data)
}

func (s *Service) LoadKey(slot int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	encoded, _ := s.readSecrets()[fmt.Sprintf("provider_%d", slot)].(string)
	if encoded == "" {
		return ""
	}
	value, err := secrets.Unprotect(encoded)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

// KeyHint is the last-four display value; never the key itself.
func KeyHint(apiKey string) string {
	if len(apiKey) <= 4 {
		return "…"
	}
	return "…" + apiKey[len(apiKey)-4:]
}

func fingerprint(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])[:16]
}

// NormalizeBaseURL keeps the same HTTPS-only contract as shared/ai_gateway.py.
func NormalizeBaseURL(value string) (string, error) {
	raw := strings.TrimRight(strings.TrimSpace(value), "/")
	if raw == "" {
		return "", nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("API URL phai la dia chi HTTPS hop le, vi du https://yk.dbgai.xy")
	}
	if parsed.Hostname() == "" || parsed.User != nil ||
		(!strings.EqualFold(parsed.Scheme, "https") &&
			!(strings.EqualFold(parsed.Scheme, "http") && isLoopbackHost(parsed.Hostname()))) {
		return "", fmt.Errorf("API URL phai la dia chi HTTPS hop le, vi du https://yk.dbgai.xy")
	}
	path := strings.TrimRight(parsed.Path, "/")
	if !strings.HasSuffix(strings.ToLower(path), "/v1") {
		path += "/v1"
	}
	// Loopback providers (Ollama, LM Studio, the offline test stub) may speak
	// plain HTTP: the traffic never leaves the machine.
	return strings.ToLower(parsed.Scheme) + "://" + parsed.Host + path, nil
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(strings.Trim(host, "[]")) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

// --- DB mirror ------------------------------------------------------------

// Sync mirrors the five config slots into the providers table.
func (s *Service) Sync() error {
	config := s.LoadConfig()
	bySlot := map[int]map[string]any{}
	for _, item := range config.Providers {
		slot, ok := slotOf(item)
		if !ok {
			continue
		}
		bySlot[slot] = item
	}
	existing := map[string]bool{}
	rows, err := s.db.Query("SELECT id FROM providers")
	if err != nil {
		return err
	}
	for _, row := range rows {
		existing[asString(row["id"])] = true
	}
	revision := s.configRevision()
	for slot := 1; slot <= MaxSlots; slot++ {
		item := bySlot[slot]
		if item == nil {
			continue
		}
		providerID := ProviderIDFor(slot)
		key := s.LoadKey(slot)
		baseURL, err := NormalizeBaseURL(asString(item["base_url"]))
		if err != nil {
			baseURL = asString(item["base_url"])
		}
		name := asString(item["name"])
		if name == "" {
			if slotName, ok := slotNames[slot]; ok {
				name = slotName
			} else {
				name = fmt.Sprintf("API %d", slot)
			}
		}
		model := asString(item["model"])
		if model == "" {
			model = config.Model
		}
		enabled := 0
		if truthy(item["enabled"]) && baseURL != "" {
			enabled = 1
		}
		builtin := 0
		if truthy(item["builtin"]) {
			builtin = 1
		}
		var print any
		var hint any
		if key != "" {
			print = fingerprint(key)
			hint = KeyHint(key)
		}
		hasKey := 0
		if key != "" {
			hasKey = 1
		}
		if existing[providerID] {
			_, err = s.db.Exec("UPDATE providers SET name = ?, base_url = ?, model = ?, priority = ?, "+
				"enabled = ?, builtin = ?, has_key = ?, key_hint = ?, credential_fingerprint = ?, "+
				"config_revision = ? WHERE id = ?",
				name, baseURL, model, slot, enabled, builtin, hasKey, hint, print, revision, providerID)
		} else {
			_, err = s.db.Exec("INSERT INTO providers (id, name, base_url, model, priority, enabled, "+
				"builtin, health_state, has_key, key_hint, credential_fingerprint, config_revision, "+
				"error_rate, inflight) VALUES (?, ?, ?, ?, ?, ?, ?, 'unknown', ?, ?, ?, ?, 0, 0)",
				providerID, name, baseURL, model, slot, enabled, builtin, hasKey, hint, print, revision)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func slotOf(item map[string]any) (int, bool) {
	switch typed := item["priority"].(type) {
	case float64:
		return int(typed), true
	case int:
		return typed, true
	case string:
		parsed, err := strconv.Atoi(typed)
		return parsed, err == nil
	}
	return 0, false
}

// --- health ---------------------------------------------------------------

// RefreshHealth recomputes health_state from the stored failure counters and
// returns the same summary shape as provider_registry.refresh_health.
func (s *Service) RefreshHealth() (map[string]any, error) {
	if err := s.Sync(); err != nil {
		return nil, err
	}
	rows, err := s.db.Query("SELECT * FROM providers ORDER BY priority ASC")
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	for _, row := range rows {
		health := "unknown"
		var openUntil any
		if !truthy(row["enabled"]) {
			health = "disabled"
		} else if asString(row["last_error_code"]) == "auth_failed" && s.recent(row["last_check_at"], now, 300*time.Second) {
			health = "auth_error"
		} else if asFloat(row["error_rate"]) > 0.2 {
			health = "degraded"
		} else if truthy(row["has_key"]) {
			health = "healthy"
		}
		if existing := asString(row["health_state"]); existing == "circuit_open" || existing == "auth_error" {
			// The Python gateway owns the live circuit breaker; keep an open
			// circuit visible until a key change or a successful test clears it.
			if asString(row["last_error_code"]) == "auth_failed" || asString(row["circuit_open_until"]) != "" {
				health = existing
				if value := asString(row["circuit_open_until"]); value != "" {
					openUntil = value
				}
			}
		}
		if _, err := s.db.Exec("UPDATE providers SET health_state = ?, circuit_open_until = ? WHERE id = ?",
			health, openUntil, asString(row["id"])); err != nil {
			return nil, err
		}
	}
	return s.HealthSummary()
}

// HealthSummary reports per-provider health and whether every provider is down.
func (s *Service) HealthSummary() (map[string]any, error) {
	rows, err := s.db.Query("SELECT * FROM providers ORDER BY priority ASC")
	if err != nil {
		return nil, err
	}
	items := make([]any, 0, len(rows))
	usable := 0
	for _, row := range rows {
		items = append(items, map[string]any{
			"id":                 row["id"],
			"name":               row["name"],
			"model":              row["model"],
			"priority":           row["priority"],
			"health_state":       row["health_state"],
			"inflight":           row["inflight"],
			"error_rate":         row["error_rate"],
			"last_check_at":      row["last_check_at"],
			"circuit_open_until": row["circuit_open_until"],
		})
		if truthy(row["enabled"]) && asString(row["health_state"]) != "circuit_open" && asString(row["health_state"]) != "auth_error" {
			usable++
		}
	}
	return map[string]any{
		"all_down":   len(rows) > 0 && usable == 0,
		"checked_at": Now(),
		"providers":  items,
	}, nil
}

// Now mirrors the Python helper's local ISO timestamp.
func Now() string {
	return time.Now().Format("2006-01-02T15:04:05-07:00")
}

func (s *Service) recent(value any, now time.Time, window time.Duration) bool {
	parsed, ok := jsonx.ParseTime(asString(value))
	if !ok {
		return false
	}
	return now.Sub(parsed) <= window
}

// --- CRUD -----------------------------------------------------------------

// CreateOrUpdate writes the config entry for one slot and re-syncs.
func (s *Service) CreateOrUpdate(slot int, payload map[string]any) (store.Row, error) {
	s.mu.Lock()
	config := s.LoadConfig()
	entries := config.Providers
	var item map[string]any
	for _, entry := range entries {
		if entrySlot, ok := slotOf(entry); ok && entrySlot == slot {
			item = entry
			break
		}
	}
	if item == nil {
		item = map[string]any{"priority": slot, "name": fmt.Sprintf("API %d", slot), "base_url": "", "enabled": false}
		entries = append(entries, item)
	}
	for _, field := range []string{"name", "base_url", "model", "enabled"} {
		if value, ok := payload[field]; ok {
			item[field] = value
		}
	}
	config.Providers = sortByPriority(entries)
	s.mu.Unlock()
	if err := s.SaveConfig(config); err != nil {
		return nil, err
	}
	if err := s.Sync(); err != nil {
		return nil, err
	}
	return s.db.GetProvider(ProviderIDFor(slot))
}

// Delete removes one provider slot, its stored key and its DB row.
func (s *Service) Delete(providerID string) (map[string]any, error) {
	slot, ok := SlotForID(providerID)
	if !ok {
		return nil, fmt.Errorf("Không tìm thấy provider.")
	}
	if err := s.SaveKey(slot, ""); err != nil {
		return nil, err
	}
	s.mu.Lock()
	config := s.LoadConfig()
	entries := make([]map[string]any, 0, len(config.Providers))
	found := false
	for _, entry := range config.Providers {
		if entrySlot, ok := slotOf(entry); ok && entrySlot == slot {
			found = true
			continue
		}
		entries = append(entries, entry)
	}
	config.Providers = entries
	s.mu.Unlock()
	if !found {
		return nil, fmt.Errorf("Không tìm thấy provider.")
	}
	if err := s.SaveConfig(config); err != nil {
		return nil, err
	}
	if err := s.Sync(); err != nil {
		return nil, err
	}
	return map[string]any{"deleted": true, "provider_id": providerID}, nil
}

// Patch applies config fields for an existing provider id.
func (s *Service) Patch(providerID string, payload map[string]any) (store.Row, error) {
	slot, ok := SlotForID(providerID)
	if !ok {
		return nil, fmt.Errorf("Không tìm thấy provider.")
	}
	row, err := s.CreateOrUpdate(slot, payload)
	if err != nil {
		return nil, err
	}
	if _, err := s.RefreshHealth(); err != nil {
		return nil, err
	}
	return s.db.GetProvider(asString(row["id"]))
}

// SetKey stores a key (or clears it) and re-syncs.
func (s *Service) SetKey(providerID, apiKey string) (store.Row, error) {
	slot, ok := SlotForID(providerID)
	if !ok {
		return nil, fmt.Errorf("Không tìm thấy provider.")
	}
	if err := s.SaveKey(slot, apiKey); err != nil {
		return nil, err
	}
	if err := s.Sync(); err != nil {
		return nil, err
	}
	// A new credential invalidates any open circuit.
	if _, err := s.db.Exec("UPDATE providers SET health_state = 'unknown', circuit_open_until = NULL, "+
		"failure_count = 0, error_rate = 0, last_error_code = NULL WHERE id = ?", providerID); err != nil {
		return nil, err
	}
	if _, err := s.RefreshHealth(); err != nil {
		return nil, err
	}
	return s.db.GetProvider(providerID)
}

// Test calls exactly one provider through the AI service.
func (s *Service) Test(ctx context.Context, providerID string) (map[string]any, error) {
	row, err := s.db.GetProvider(providerID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, fmt.Errorf("Không tìm thấy provider.")
	}
	if !truthy(row["enabled"]) {
		_, _ = s.RefreshHealth()
		return map[string]any{"ok": false, "error_code": "PROVIDER_DISABLED", "latency_ms": nil}, nil
	}
	slot, ok := SlotForID(providerID)
	config := s.LoadConfig()
	var item map[string]any
	for _, entry := range config.Providers {
		if entrySlot, found := slotOf(entry); found && entrySlot == slot {
			item = entry
			break
		}
	}
	if !ok || item == nil {
		return nil, fmt.Errorf("Không tìm thấy provider trong cấu hình.")
	}
	prov, ok := s.providerValue(item, slot)
	if !ok {
		_, _ = s.RefreshHealth()
		return map[string]any{"ok": false, "error_code": "PROVIDER_NO_KEY", "latency_ms": nil}, nil
	}
	started := time.Now()
	storeFalse := false
	result, callErr := s.gateway.CallOne(ctx, prov, ai.ResponsesRequest{
		Instructions:     "Reply briefly to the customer. Use the language tool when appropriate.",
		Input:            "Hello world. Reply with OK only.",
		MaxOutputTokens:  64,
		Reasoning:        map[string]any{"effort": "low"},
		Text:             map[string]any{"verbosity": "low"},
		Tools:            []map[string]any{providerProbeTool()},
		ToolChoice:       "auto",
		Store:            &storeFalse,
		SafetyIdentifier: "provider_probe",
		Include:          []string{},
	})
	latency := int(time.Since(started).Milliseconds())
	if callErr != nil {
		code := providerErrorCode(callErr)
		_, _ = s.db.Exec("UPDATE providers SET last_check_at = ?, failure_count = failure_count + 1, "+
			"last_error_code = ? WHERE id = ?", Now(), code, providerID)
		_, _ = s.RefreshHealth()
		detail := callErr.Error()
		if len(detail) > 200 {
			detail = detail[:200]
		}
		return map[string]any{"ok": false, "error_code": code, "latency_ms": latency, "detail": detail}, nil
	}
	_, _ = s.db.Exec("UPDATE providers SET last_check_at = ?, error_rate = 0, failure_count = 0, "+
		"last_error_code = NULL, health_state = 'healthy', circuit_open_until = NULL WHERE id = ?",
		Now(), providerID)
	_, _ = s.RefreshHealth()
	model := ""
	if result != nil {
		model = result.Model
	}
	return map[string]any{"ok": true, "error_code": nil, "latency_ms": latency, "model": model}, nil
}

// Reorder rewrites priority order and returns an undo token.
func (s *Service) Reorder(order []string) (map[string]any, error) {
	rows, err := s.db.Query("SELECT id FROM providers ORDER BY priority ASC")
	if err != nil {
		return nil, err
	}
	current := make([]string, 0, len(rows))
	for _, row := range rows {
		current = append(current, asString(row["id"]))
	}
	if !sameSet(order, current) {
		return nil, fmt.Errorf("Danh sách thứ tự provider không hợp lệ.")
	}
	config := s.LoadConfig()
	bySlot := map[int]map[string]any{}
	for _, item := range config.Providers {
		if slot, ok := slotOf(item); ok {
			bySlot[slot] = item
		}
	}
	newProviders := make([]map[string]any, 0, len(order))
	for index, providerID := range order {
		slot, ok := SlotForID(providerID)
		if !ok {
			continue
		}
		item := map[string]any{}
		for key, value := range bySlot[slot] {
			item[key] = value
		}
		item["priority"] = index + 1
		if asString(item["name"]) == "" {
			if slotName, ok := slotNames[slot]; ok {
				item["name"] = slotName
			} else {
				item["name"] = fmt.Sprintf("API %d", slot)
			}
		}
		newProviders = append(newProviders, item)
	}
	config.Providers = newProviders
	if err := s.SaveConfig(config); err != nil {
		return nil, err
	}
	token := "uo_" + jsonx.Hex(3)
	expires := time.Now().Add(10 * time.Minute).Format("2006-01-02T15:04:05-07:00")
	previous, _ := json.Marshal(current)
	if _, err := s.db.Exec("INSERT INTO provider_order_undo (token, previous_order, expires_at) VALUES (?, ?, ?)",
		token, string(previous), expires); err != nil {
		return nil, err
	}
	if err := s.Sync(); err != nil {
		return nil, err
	}
	return map[string]any{
		"order":           order,
		"previous_order":  current,
		"undo_token":      token,
		"undo_expires_at": expires,
	}, nil
}

// UndoOrder restores the previous order stored with the token.
func (s *Service) UndoOrder(token string) (map[string]any, error) {
	row, err := s.db.QueryOne("SELECT * FROM provider_order_undo WHERE token = ?", token)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, fmt.Errorf("Mã hoàn tác không hợp lệ.")
	}
	expires, ok := jsonx.ParseTime(asString(row["expires_at"]))
	if !ok || time.Now().UTC().After(expires) {
		return nil, fmt.Errorf("Mã hoàn tác đã hết hạn.")
	}
	var previous []string
	if err := json.Unmarshal([]byte(asString(row["previous_order"])), &previous); err != nil {
		return nil, fmt.Errorf("Mã hoàn tác không hợp lệ.")
	}
	if _, err := s.Reorder(previous); err != nil {
		return nil, err
	}
	if _, err := s.db.Exec("DELETE FROM provider_order_undo WHERE token = ?", token); err != nil {
		return nil, err
	}
	return map[string]any{"order": previous}, nil
}

// --- assist AI ------------------------------------------------------------

// GetAssist returns the non-secret assist configuration.
func (s *Service) GetAssist() map[string]any {
	config := s.LoadConfig()
	item := config.Assist
	if item == nil {
		item = map[string]any{}
	}
	baseURL := asString(item["base_url"])
	model := asString(item["model"])
	enabled := truthy(item["enabled"])
	key := s.LoadAssistKey()
	configured := baseURL != "" && model != ""
	if configured && !enabled {
		configured = false
	}
	out := map[string]any{
		"base_url":   baseURL,
		"model":      model,
		"enabled":    enabled,
		"configured": configured,
		"has_key":    key != "",
		"key_hint":   "",
	}
	if key != "" {
		out["key_hint"] = KeyHint(key)
	}
	return out
}

// SaveAssist stores non-secret fields.
func (s *Service) SaveAssist(payload map[string]any) (map[string]any, error) {
	config := s.LoadConfig()
	item := config.Assist
	if item == nil {
		item = map[string]any{}
	}
	for _, field := range []string{"base_url", "model", "enabled"} {
		if value, ok := payload[field]; ok {
			item[field] = value
		}
	}
	config.Assist = item
	if err := s.SaveConfig(config); err != nil {
		return nil, err
	}
	return s.GetAssist(), nil
}

// SaveAssistKey stores or clears the assist API key.
func (s *Service) SaveAssistKey(apiKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data := s.readSecrets()
	value := strings.TrimSpace(apiKey)
	if value == "" {
		delete(data, "assist_key")
	} else {
		encoded, err := secrets.Protect(value)
		if err != nil {
			return err
		}
		data["assist_key"] = encoded
	}
	return s.writeSecrets(data)
}

// LoadAssistKey decrypts the assist key.
func (s *Service) LoadAssistKey() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	encoded, _ := s.readSecrets()["assist_key"].(string)
	if encoded == "" {
		return ""
	}
	value, err := secrets.Unprotect(encoded)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

// AssistConfigured reports whether the assist model can be used.
func (s *Service) AssistConfigured() bool {
	info := s.GetAssist()
	return truthy(info["configured"])
}

// TestAssist verifies the assistant API directly through the gateway.
func (s *Service) TestAssist(ctx context.Context) map[string]any {
	prov, ok := s.assistProvider()
	if !ok {
		return map[string]any{"ok": false, "error_code": "ASSIST_NOT_CONFIGURED", "latency_ms": nil}
	}
	started := time.Now()
	result, err := s.gateway.CallOne(ctx, prov, ai.ResponsesRequest{
		Input: "Reply with OK only.", MaxOutputTokens: 16,
	})
	latency := int(time.Since(started).Milliseconds())
	if err != nil {
		return map[string]any{"ok": false, "error_code": "ASSIST_CALL_FAILED", "latency_ms": latency, "detail": err.Error()}
	}
	reply := ""
	if result != nil {
		reply = strings.TrimSpace(result.OutputText)
	}
	if reply == "" {
		reply = "OK"
	}
	return map[string]any{"ok": true, "error_code": nil, "latency_ms": latency, "model": prov.Model, "reply": reply}
}

// assistModelsTimeout caps the model-list request: it powers a setup button,
// so an unresponsive API must not hang the drawer.
const assistModelsTimeout = 20 * time.Second

const (
	modelScanProbeTimeout = 15 * time.Second
	modelScanTotalTimeout = 60 * time.Second
	modelScanConcurrency  = 4
	modelScanLimit        = 30
)

// ModelProbe is one model discovered from /models and then probed with the
// same Responses request the bot gateway uses.
type ModelProbe struct {
	ID        string `json:"id"`
	OK        bool   `json:"ok"`
	LatencyMS int    `json:"latency_ms"`
	ErrorCode string `json:"error_code,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// ModelScan is the result of listing and probing a provider's chat models.
type ModelScan struct {
	Models       []ModelProbe `json:"models"`
	Count        int          `json:"count"`
	WorkingCount int          `json:"working_count"`
}

// ListAssistModels asks an OpenAI-compatible API for its model list so the
// operator can pick a model instead of typing one. The explicit key wins;
// when it is empty the stored assist key is used.
func (s *Service) ListAssistModels(ctx context.Context, baseURL, apiKey string) ([]string, error) {
	endpoint, err := NormalizeBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	if endpoint == "" {
		return nil, fmt.Errorf("ASSIST_INPUT_INVALID: chưa có địa chỉ API.")
	}
	key := strings.TrimSpace(apiKey)
	if key == "" {
		key = s.LoadAssistKey()
	}
	if key == "" {
		return nil, fmt.Errorf("ASSIST_INPUT_INVALID: chưa có API key.")
	}
	return s.listModels(ctx, endpoint, key)
}

func (s *Service) listModels(ctx context.Context, endpoint, key string) ([]string, error) {
	callCtx, cancel := context.WithTimeout(ctx, assistModelsTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(callCtx, http.MethodGet, endpoint+"/models", nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+key)
	response, err := s.gateway.HTTP.Do(request)
	if err != nil {
		return nil, fmt.Errorf("không kết nối được API: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode >= 400 {
		return nil, fmt.Errorf("API trả lỗi %d: %s", response.StatusCode, providerErrorDetail(body))
	}
	return modelIDsFrom(body)
}

// ScanModels lists the provider's chat models and probes each one with a small
// Responses request, so the operator can see which models actually run rather
// than trusting /models (which may include models the key's group cannot use).
// The draft base_url/key win over the saved provider; provider_id supplies the
// stored key when the drawer leaves the key field empty.
func (s *Service) ScanModels(ctx context.Context, baseURL, apiKey, providerID string) (ModelScan, error) {
	endpoint, err := NormalizeBaseURL(baseURL)
	if err != nil {
		return ModelScan{}, err
	}
	if endpoint == "" {
		return ModelScan{}, fmt.Errorf("PROVIDER_INPUT_INVALID: chưa có địa chỉ API.")
	}
	key := strings.TrimSpace(apiKey)
	if key == "" && strings.TrimSpace(providerID) != "" {
		if slot, ok := SlotForID(strings.TrimSpace(providerID)); ok {
			key = s.LoadKey(slot)
		}
	}
	if key == "" {
		return ModelScan{}, fmt.Errorf("PROVIDER_INPUT_INVALID: chưa có API key.")
	}
	ids, err := s.listModels(ctx, endpoint, key)
	if err != nil {
		return ModelScan{}, err
	}
	ids = chatModelIDs(ids)
	if len(ids) > modelScanLimit {
		ids = ids[:modelScanLimit]
	}
	results := make([]ModelProbe, len(ids))
	scanCtx, cancel := context.WithTimeout(ctx, modelScanTotalTimeout)
	defer cancel()
	sem := make(chan struct{}, modelScanConcurrency)
	var wg sync.WaitGroup
	for index, id := range ids {
		wg.Add(1)
		go func(index int, id string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[index] = s.probeModel(scanCtx, endpoint, key, id)
		}(index, id)
	}
	wg.Wait()
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].OK != results[j].OK {
			return results[i].OK
		}
		if results[i].OK && results[i].LatencyMS != results[j].LatencyMS {
			return results[i].LatencyMS < results[j].LatencyMS
		}
		return results[i].ID < results[j].ID
	})
	working := 0
	for _, result := range results {
		if result.OK {
			working++
		}
	}
	return ModelScan{Models: results, Count: len(results), WorkingCount: working}, nil
}

func (s *Service) probeModel(ctx context.Context, endpoint, key, model string) ModelProbe {
	callCtx, cancel := context.WithTimeout(ctx, modelScanProbeTimeout)
	defer cancel()
	storeFalse := false
	started := time.Now()
	_, err := s.gateway.CallOne(callCtx, ai.Provider{
		Name: model, BaseURL: endpoint, APIKey: key, Model: model,
	}, ai.ResponsesRequest{
		Instructions:     "Reply briefly to the customer. Use the language tool when appropriate.",
		Input:            "Hello world. Reply with OK only.",
		MaxOutputTokens:  64,
		Reasoning:        map[string]any{"effort": "low"},
		Text:             map[string]any{"verbosity": "low"},
		Tools:            []map[string]any{providerProbeTool()},
		ToolChoice:       "auto",
		Store:            &storeFalse,
		SafetyIdentifier: "provider_probe",
		Include:          []string{},
	})
	latency := int(time.Since(started).Milliseconds())
	if err != nil {
		detail := err.Error()
		if len(detail) > 300 {
			detail = detail[:300]
		}
		return ModelProbe{ID: model, LatencyMS: latency, ErrorCode: providerErrorCode(err), Detail: detail}
	}
	return ModelProbe{ID: model, OK: true, LatencyMS: latency}
}

// chatModelIDs drops obvious non-chat models so the scan does not waste probe
// calls on image or embedding endpoints.
func chatModelIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		lower := strings.ToLower(id)
		if strings.Contains(lower, "image") ||
			strings.Contains(lower, "embedding") ||
			strings.Contains(lower, "tts") ||
			strings.Contains(lower, "whisper") ||
			strings.Contains(lower, "moderation") {
			continue
		}
		out = append(out, id)
	}
	return out
}

// providerErrorDetail extracts the human message from an OpenAI-style error
// body, falling back to the raw (bounded) text.
func providerErrorDetail(body []byte) string {
	var decoded struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &decoded); err == nil {
		if text := strings.TrimSpace(decoded.Error.Message); text != "" {
			return text
		}
		if text := strings.TrimSpace(decoded.Message); text != "" {
			return text
		}
	}
	text := strings.TrimSpace(string(body))
	if len(text) > 300 {
		text = text[:300]
	}
	if text == "" {
		return "không rõ"
	}
	return text
}

// modelIDsFrom accepts the common model-list shapes: {"data":[…]},
// {"models":[…]} or a plain array, with string entries or objects carrying
// id/name. Duplicates are dropped and the API order is preserved.
func modelIDsFrom(body []byte) ([]string, error) {
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, fmt.Errorf("API trả về dữ liệu không phải JSON.")
	}
	var entries []any
	switch typed := decoded.(type) {
	case []any:
		entries = typed
	case map[string]any:
		for _, field := range []string{"data", "models"} {
			if list, ok := typed[field].([]any); ok {
				entries = list
				break
			}
		}
	}
	ids := make([]string, 0, len(entries))
	seen := map[string]bool{}
	for _, entry := range entries {
		id := ""
		switch typed := entry.(type) {
		case string:
			id = strings.TrimSpace(typed)
		case map[string]any:
			id = strings.TrimSpace(asString(typed["id"]))
			if id == "" {
				id = strings.TrimSpace(asString(typed["name"]))
			}
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, nil
}

// AssistOutcome is the parsed result of one assist rewrite.
type AssistOutcome struct {
	// Text is the rewritten message.
	Text string
	// Fallback is true when the assist API failed (or was not configured) and
	// the normal provider chain answered instead.
	Fallback bool
	// Provider names which model slot produced the text ("assist" or the
	// provider name from the main chain).
	Provider string
}

// assistCallTimeout caps one assist attempt. The operator waits in a dialog,
// so a slow assist API must not hold the rewrite for the full gateway timeout.
const assistCallTimeout = 60 * time.Second

// RewriteAssist applies the assistant model to one operator draft. When the
// assist API errors, the draft is retried with the normal provider chain so
// the operator still gets a rewrite ("đẩy lại bên AI thường").
func (s *Service) RewriteAssist(ctx context.Context, text, instruction string) (AssistOutcome, error) {
	source := strings.TrimSpace(text)
	ask := strings.TrimSpace(instruction)
	if source == "" {
		return AssistOutcome{}, fmt.Errorf("ASSIST_INPUT_INVALID: Tin nhắn trống. Hãy nhập nội dung trước khi nhờ AI viết lại.")
	}
	if ask == "" {
		return AssistOutcome{}, fmt.Errorf("ASSIST_INPUT_INVALID: Chưa có yêu cầu. Ví dụ: 'đổi qua tiếng Anh', 'lịch sự hơn'.")
	}
	prompt := "Yêu cầu: " + ask + "\n\nTin nhắn gốc:\n" + source
	if prov, ok := s.assistProvider(); ok {
		callCtx, cancel := context.WithTimeout(ctx, assistCallTimeout)
		defer cancel()
		result, err := s.gateway.CallOne(callCtx, prov, ai.ResponsesRequest{
			Instructions: assistSystemPrompt, Input: prompt, MaxOutputTokens: 2048,
		})
		if err == nil && result != nil && strings.TrimSpace(result.OutputText) != "" {
			return AssistOutcome{Text: strings.TrimSpace(result.OutputText), Provider: prov.Name}, nil
		}
	}
	return s.rewriteAssistFallback(ctx, prompt)
}

// rewriteAssistFallback runs the same rewrite through the enabled providers
// with the gateway's usual failover, circuit breaking and retry/backoff.
func (s *Service) rewriteAssistFallback(ctx context.Context, prompt string) (AssistOutcome, error) {
	chain, revision, err := s.EnabledProviders()
	if err != nil || len(chain) == 0 {
		return AssistOutcome{}, fmt.Errorf("ASSIST_NOT_CONFIGURED: chưa cấu hình AI hỗ trợ lẫn API AI thường.")
	}
	result, err := s.gateway.CreateResponse(ctx, chain, ai.ResponsesRequest{
		Instructions: assistSystemPrompt, Input: prompt, MaxOutputTokens: 2048,
	}, revision)
	if err != nil {
		return AssistOutcome{}, fmt.Errorf("AI hỗ trợ không trả lời được.")
	}
	out := ""
	if result != nil {
		out = strings.TrimSpace(result.OutputText)
	}
	if out == "" {
		return AssistOutcome{}, fmt.Errorf("ASSIST_EMPTY_RESPONSE")
	}
	return AssistOutcome{Text: out, Fallback: true, Provider: result.ProviderName}, nil
}

const assistSystemPrompt = "Bạn là công cụ hỗ trợ soạn tin nhắn cho nhân viên chăm sóc khách hàng. " +
	"Viết lại tin nhắn của nhân viên theo ĐÚNG yêu cầu được đưa ra " +
	"(ví dụ: đổi sang ngôn ngữ khác, lịch sự hơn, ngắn gọn hơn, sửa chính tả). " +
	"Giữ nguyên tên riêng, số điện thoại, đường dẫn và cảm giác chung của tin. " +
	"Chỉ trả về nội dung tin nhắn đã viết lại, không giải thích, không thêm dấu ngoặc kép."

// TranslateAssist translates one message into the operator-selected language
// through the same assist slot (falling back to the main provider chain).
func (s *Service) TranslateAssist(ctx context.Context, text, language string) (AssistOutcome, error) {
	source := strings.TrimSpace(text)
	target := strings.TrimSpace(language)
	if source == "" {
		return AssistOutcome{}, fmt.Errorf("ASSIST_INPUT_INVALID: Tin nhắn trống. Không có nội dung để dịch.")
	}
	if target == "" {
		return AssistOutcome{}, fmt.Errorf("ASSIST_INPUT_INVALID: Chưa chọn ngôn ngữ đích trong plugin Dịch tin nhắn.")
	}
	prompt := "Ngôn ngữ đích: " + target + "\n\nTin nhắn gốc:\n" + source
	if prov, ok := s.assistProvider(); ok {
		callCtx, cancel := context.WithTimeout(ctx, assistCallTimeout)
		defer cancel()
		result, err := s.gateway.CallOne(callCtx, prov, ai.ResponsesRequest{
			Instructions: translateSystemPrompt, Input: prompt, MaxOutputTokens: 2048,
		})
		if err == nil && result != nil && strings.TrimSpace(result.OutputText) != "" {
			return AssistOutcome{Text: strings.TrimSpace(result.OutputText), Provider: prov.Name}, nil
		}
	}
	return s.translateAssistFallback(ctx, prompt)
}

func (s *Service) translateAssistFallback(ctx context.Context, prompt string) (AssistOutcome, error) {
	chain, revision, err := s.EnabledProviders()
	if err != nil || len(chain) == 0 {
		return AssistOutcome{}, fmt.Errorf("ASSIST_NOT_CONFIGURED: chưa cấu hình API dịch vụ lẫn API AI thường.")
	}
	result, err := s.gateway.CreateResponse(ctx, chain, ai.ResponsesRequest{
		Instructions: translateSystemPrompt, Input: prompt, MaxOutputTokens: 2048,
	}, revision)
	if err != nil {
		return AssistOutcome{}, fmt.Errorf("API dịch vụ không trả lời được.")
	}
	out := ""
	if result != nil {
		out = strings.TrimSpace(result.OutputText)
	}
	if out == "" {
		return AssistOutcome{}, fmt.Errorf("ASSIST_EMPTY_RESPONSE")
	}
	return AssistOutcome{Text: out, Fallback: true, Provider: result.ProviderName}, nil
}

const translateSystemPrompt = "Bạn là công cụ dịch tin nhắn chăm sóc khách hàng. " +
	"Dịch tin nhắn sang đúng ngôn ngữ đích được yêu cầu. " +
	"Giữ nguyên tên riêng, số điện thoại, đường dẫn, emoji và sắc thái của tin. " +
	"Chỉ trả về bản dịch, không giải thích, không thêm dấu ngoặc kép."

// providerValue builds the ai.Provider value for one configured slot.
func (s *Service) providerValue(item map[string]any, slot int) (ai.Provider, bool) {
	baseURL, err := NormalizeBaseURL(asString(item["base_url"]))
	if err != nil || baseURL == "" {
		return ai.Provider{}, false
	}
	builtin := truthy(item["builtin"])
	key := s.LoadKey(slot)
	if key == "" && !builtin {
		return ai.Provider{}, false
	}
	model := asString(item["model"])
	if model == "" {
		model = s.LoadConfig().Model
	}
	name := asString(item["name"])
	if name == "" {
		name = slotNames[slot]
	}
	return ai.Provider{Priority: slot, Name: name, BaseURL: baseURL, APIKey: key, Model: model, Builtin: builtin}, true
}

// assistProvider builds the ai.Provider value for the assistant model.
func (s *Service) assistProvider() (ai.Provider, bool) {
	config := s.LoadConfig()
	item := config.Assist
	if item == nil || !truthy(item["enabled"]) {
		return ai.Provider{}, false
	}
	baseURL, err := NormalizeBaseURL(asString(item["base_url"]))
	if err != nil || baseURL == "" {
		return ai.Provider{}, false
	}
	model := asString(item["model"])
	if model == "" {
		model = config.Model
	}
	if model == "" {
		return ai.Provider{}, false
	}
	key := s.LoadAssistKey()
	if key == "" {
		return ai.Provider{}, false
	}
	return ai.Provider{Priority: 99, Name: "assist", BaseURL: baseURL, APIKey: key, Model: model}, true
}

func providerProbeTool() map[string]any {
	return map[string]any{
		"type":        "function",
		"name":        "set_contact_language",
		"description": "Record the customer's language.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"language": map[string]any{"type": "string"},
			},
			"required":             []any{"language"},
			"additionalProperties": false,
		},
		"strict": true,
	}
}

func providerErrorCode(err error) string {
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "401") || strings.Contains(text, "403") || strings.Contains(text, "unauthorized"):
		return "auth_failed"
	case strings.Contains(text, "429") || strings.Contains(text, "rate"):
		return "rate_limited"
	case strings.Contains(text, "400") || strings.Contains(text, "422"):
		return "bad_request"
	}
	return "provider_error"
}

// EnabledProviders returns the enabled providers in priority order plus the
// config revision used to key the AI gateway circuit breaker. It implements
// ai.ProviderSource, so the Go brain can call providers without an import cycle.
func (s *Service) EnabledProviders() ([]ai.Provider, string, error) {
	config := s.LoadConfig()
	revision := s.configRevision()
	out := make([]ai.Provider, 0, len(config.Providers))
	for _, item := range config.Providers {
		if !truthy(item["enabled"]) {
			continue
		}
		slot, ok := slotOf(item)
		if !ok {
			continue
		}
		baseURL, err := NormalizeBaseURL(asString(item["base_url"]))
		if err != nil || baseURL == "" {
			continue
		}
		builtin := truthy(item["builtin"])
		key := s.LoadKey(slot)
		if key == "" && !builtin {
			continue
		}
		model := asString(item["model"])
		if model == "" {
			model = config.Model
		}
		name := asString(item["name"])
		if name == "" {
			name = slotNames[slot]
		}
		out = append(out, ai.Provider{
			Priority: slot,
			Name:     name,
			BaseURL:  baseURL,
			APIKey:   key,
			Model:    model,
			Builtin:  builtin,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Priority < out[j].Priority })
	return out, revision, nil
}

// --- helpers --------------------------------------------------------------

func sortByPriority(entries []map[string]any) []map[string]any {
	out := make([]map[string]any, len(entries))
	copy(out, entries)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0; j-- {
			left, _ := slotOf(out[j-1])
			right, _ := slotOf(out[j])
			if left <= right {
				break
			}
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}

func sameSet(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	count := map[string]int{}
	for _, item := range left {
		count[item]++
	}
	for _, item := range right {
		count[item]--
		if count[item] < 0 {
			return false
		}
	}
	return true
}

func truthy(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		}
	}
	return false
}

func asFloat(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case int64:
		return float64(typed)
	case int:
		return float64(typed)
	case string:
		parsed, _ := strconv.ParseFloat(typed, 64)
		return parsed
	}
	return 0
}

func asString(value any) string { return jsonx.AsString(value) }
