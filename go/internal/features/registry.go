// Package features reads the JSON plugin manifests shared with the Python AI
// service and resolves the effective plugin state for one bot.
//
// The manifests live in shared/features/manifests so a new plugin only needs a
// new file. Go owns the listing/validation endpoints; the Python service keeps
// the rule engine in the first Go release (plan section 5).
package features

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// SuitePlugins are the advanced plugins unlocked by the per-bot AI suite.
// Safety, hygiene and core code plugins remain available on every plan.
var SuitePlugins = map[string]bool{
	"smart_chat":        true,
	"product_pitch":     true,
	"send_image":        true,
	"multi_send":        true,
	"auto_language":     true,
	"language_lock":     true,
	"language_choice":   true,
	"lead_insight":      true,
	"auto_label":        true,
	"chat_summary":      true,
	"reply_suggestions": true,
	"followup":          true,
	"web_search":        true,
	"escalation_guard":  true,
	"ai_auto_off":       true,
}

func IsSuite(code string) bool { return SuitePlugins[code] }

// ConfigSpec is one option in a manifest's config_schema.
type ConfigSpec struct {
	Type    string           `json:"type"`
	Style   string           `json:"style,omitempty"`
	Label   string           `json:"label,omitempty"`
	Default any              `json:"default"`
	Min     *float64         `json:"min"`
	Max     *float64         `json:"max"`
	Options []map[string]any `json:"options"`
	// Secret marks a write-only value. API responses must redact it; an empty
	// PATCH value keeps the stored value instead of erasing it.
	Secret bool `json:"secret,omitempty"`
}

// SecretMask is only a UI/API placeholder. It is never stored as a value.
const SecretMask = "••••••••"

// SecretKeys returns the manifest's write-only config keys.
func (m Manifest) SecretKeys() map[string]bool {
	out := map[string]bool{}
	for key, spec := range m.ConfigSchema {
		if spec.Secret {
			out[key] = true
		}
	}
	return out
}

// RedactConfig returns a shallow copy without secret values. Callers that need
// to tell the UI whether a secret is configured use SecretConfigured.
func RedactConfig(manifest Manifest, config map[string]any) map[string]any {
	out := make(map[string]any, len(config))
	for key, value := range config {
		if manifest.ConfigSchema[key].Secret {
			continue
		}
		out[key] = value
	}
	return out
}

// SecretConfigured reports which secret fields have a non-empty stored value.
func SecretConfigured(manifest Manifest, config map[string]any) map[string]bool {
	out := map[string]bool{}
	for key, spec := range manifest.ConfigSchema {
		if !spec.Secret {
			continue
		}
		out[key] = strings.TrimSpace(fmt.Sprint(config[key])) != ""
	}
	return out
}

// RedactPluginState redacts every secret in a stored code -> {enabled, config}
// map. It is used for bot.json mirrors and SSE payloads, not for runtime use.
func RedactPluginState(manifests []Manifest, state map[string]any) map[string]any {
	byCode := make(map[string]Manifest, len(manifests))
	for _, item := range manifests {
		byCode[item.Code] = item
	}
	out := make(map[string]any, len(state))
	for code, raw := range state {
		entry, _ := raw.(map[string]any)
		if entry == nil {
			out[code] = raw
			continue
		}
		copied := make(map[string]any, len(entry))
		for key, value := range entry {
			copied[key] = value
		}
		if config, ok := copied["config"].(map[string]any); ok {
			copied["config"] = RedactConfig(byCode[code], config)
		}
		out[code] = copied
	}
	return out
}

// BindingSpec is one runtime owner of a plugin hook. A plugin may have a Go
// binding and an AI binding on different hooks, but never two owners of the
// same (plugin, hook).
type BindingSpec struct {
	ID            string   `json:"id"`
	Runtime       string   `json:"runtime"`
	Hook          string   `json:"hook"`
	Priority      int      `json:"priority"`
	TimeoutMS     int      `json:"timeout_ms"`
	FailurePolicy string   `json:"failure_policy"`
	Capabilities  []string `json:"capabilities,omitempty"`
}

// Manifest mirrors shared/features/registry.py::Feature.
type Manifest struct {
	Code           string `json:"code"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	Icon           string `json:"icon"`
	Group          string `json:"group"`
	Order          int    `json:"order"`
	DefaultEnabled bool   `json:"default_enabled"`
	// AlwaysOn plugins resolve as enabled for every bot and cannot be switched
	// off, even when an older plugins_json stored enabled=false.
	AlwaysOn bool `json:"always_on,omitempty"`
	// Recommended marks the plugins the UI suggests first. It does not force
	// the plugin on; the operator still chooses.
	Recommended   bool                  `json:"recommended,omitempty"`
	ConfigSchema  map[string]ConfigSpec `json:"config_schema"`
	Kind          string                `json:"kind"`
	APIVersion    int                   `json:"api_version,omitempty"`
	ConfigVersion int                   `json:"config_version,omitempty"`
	Runtime       string                `json:"runtime,omitempty"`
	Hooks         []string              `json:"hooks,omitempty"`
	Priority      int                   `json:"priority,omitempty"`
	Platforms     []string              `json:"platforms,omitempty"`
	FailurePolicy string                `json:"failure_policy,omitempty"`
	TimeoutMS     int                   `json:"timeout_ms,omitempty"`
	Idempotent    *bool                 `json:"idempotent,omitempty"`
	SideEffects   []string              `json:"side_effects,omitempty"`
	Bindings      []BindingSpec         `json:"bindings,omitempty"`
}

// Registry loads manifests from a directory.
type Registry struct {
	dir string
}

// New returns a registry rooted at <bot_root>/shared/features/manifests.
func New(botRoot string) *Registry {
	return &Registry{dir: filepath.Join(botRoot, "shared", "features", "manifests")}
}

// Load returns the manifests sorted the same way Python does.
func (r *Registry) Load() []Manifest {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return []Manifest{}
	}
	out := make([]Manifest, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(r.dir, entry.Name()))
		if err != nil {
			continue
		}
		var manifest Manifest
		if err := json.Unmarshal(raw, &manifest); err != nil {
			continue
		}
		if manifest.Code == "" {
			manifest.Code = strings.TrimSuffix(entry.Name(), ".json")
		}
		if manifest.Name == "" {
			manifest.Name = manifest.Code
		}
		if manifest.Icon == "" {
			manifest.Icon = "puzzle"
		}
		if manifest.Group == "" {
			manifest.Group = "general"
		}
		if manifest.Kind == "" {
			manifest.Kind = "ai"
		}
		if manifest.ConfigSchema == nil {
			manifest.ConfigSchema = map[string]ConfigSpec{}
		}
		manifest.normalize()
		out = append(out, manifest)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].Code < out[j].Code
	})
	return out
}

// normalize fills legacy flat fields into bindings and derives the additive
// top-level view. Execution must use Bindings, not Runtime/Hooks directly.
func (m *Manifest) normalize() {
	if m.APIVersion == 0 {
		m.APIVersion = 1
	}
	if m.ConfigVersion == 0 {
		m.ConfigVersion = 1
	}
	for index := range m.Bindings {
		m.Bindings[index].Hook = normalizeHook(m.Bindings[index].Hook)
	}
	if len(m.Bindings) == 0 {
		runtime := m.Runtime
		if runtime == "" {
			runtime = "ai"
		}
		for _, hook := range m.Hooks {
			m.Bindings = append(m.Bindings, BindingSpec{
				ID: m.Code + "." + normalizeHook(hook), Runtime: runtime,
				Hook: normalizeHook(hook), Priority: m.Priority,
				TimeoutMS: m.TimeoutMS, FailurePolicy: m.FailurePolicy,
			})
		}
	}
	if len(m.Bindings) == 0 {
		return
	}
	runtimes := []string{}
	hooks := []string{}
	minPriority := m.Bindings[0].Priority
	maxTimeout := m.Bindings[0].TimeoutMS
	for _, binding := range m.Bindings {
		if !contains(runtimes, binding.Runtime) {
			runtimes = append(runtimes, binding.Runtime)
		}
		if !contains(hooks, binding.Hook) {
			hooks = append(hooks, binding.Hook)
		}
		if binding.Priority < minPriority {
			minPriority = binding.Priority
		}
		if binding.TimeoutMS > maxTimeout {
			maxTimeout = binding.TimeoutMS
		}
	}
	if m.Runtime == "" {
		if len(runtimes) == 1 {
			m.Runtime = runtimes[0]
		} else {
			m.Runtime = strings.Join(runtimes, "+")
		}
	}
	if len(m.Hooks) == 0 {
		m.Hooks = hooks
	}
	if m.Priority == 0 {
		m.Priority = minPriority
	}
	if m.TimeoutMS == 0 {
		m.TimeoutMS = maxTimeout
	}
	if m.FailurePolicy == "" {
		m.FailurePolicy = m.Bindings[0].FailurePolicy
	}
}

func normalizeHook(hook string) string {
	switch strings.TrimSpace(hook) {
	case "on_inbound", "inbound":
		return "inbound.pre_ai"
	default:
		return strings.TrimSpace(hook)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

var validHooks = map[string]bool{
	"inbound.pre_ai":    true,
	"ai.pre_prompt":     true,
	"ai.post_reply":     true,
	"ai.auxiliary":      true,
	"outbound.pre_send": true,
	"outbound.failed":   true,
	"timer.tick":        true,
	"message.ack":       true,
}

var validRuntimes = map[string]bool{"go": true, "ai": true}
var validFailures = map[string]bool{"continue": true, "retry": true, "stop": true}
var validPlatforms = map[string]bool{"whatsapp": true, "zalo": true, "messenger": true}
var validSideEffects = map[string]bool{"db": true, "send": true, "ai_call": true, "network": true}

// Validate checks the manifest contract used by the execution planner.
func (m Manifest) Validate() error {
	if strings.TrimSpace(m.Code) == "" {
		return fmt.Errorf("manifest code is empty")
	}
	if m.APIVersion <= 0 || m.ConfigVersion <= 0 {
		return fmt.Errorf("%s: api_version/config_version must be positive", m.Code)
	}
	for _, platform := range m.Platforms {
		if !validPlatforms[platform] {
			return fmt.Errorf("%s: unknown platform %q", m.Code, platform)
		}
	}
	for _, effect := range m.SideEffects {
		if !validSideEffects[effect] {
			return fmt.Errorf("%s: unknown side effect %q", m.Code, effect)
		}
	}
	if len(m.SideEffects) > 0 && m.Idempotent == nil {
		return fmt.Errorf("%s: side_effects requires idempotent", m.Code)
	}
	if len(m.Bindings) == 0 {
		return fmt.Errorf("%s: no bindings", m.Code)
	}
	seenHooks := map[string]bool{}
	for _, binding := range m.Bindings {
		if binding.ID == "" {
			return fmt.Errorf("%s: binding id is empty", m.Code)
		}
		if !validRuntimes[binding.Runtime] {
			return fmt.Errorf("%s/%s: unknown runtime %q", m.Code, binding.ID, binding.Runtime)
		}
		if !validHooks[binding.Hook] {
			return fmt.Errorf("%s/%s: unknown hook %q", m.Code, binding.ID, binding.Hook)
		}
		if seenHooks[binding.Hook] {
			return fmt.Errorf("%s: duplicate owner for hook %q", m.Code, binding.Hook)
		}
		seenHooks[binding.Hook] = true
		if binding.Priority < 0 {
			return fmt.Errorf("%s/%s: negative priority", m.Code, binding.ID)
		}
		if binding.TimeoutMS <= 0 {
			return fmt.Errorf("%s/%s: timeout_ms must be positive", m.Code, binding.ID)
		}
		if !validFailures[binding.FailurePolicy] {
			return fmt.Errorf("%s/%s: unknown failure_policy %q", m.Code, binding.ID, binding.FailurePolicy)
		}
	}
	return nil
}

// ValidateAll catches duplicate plugin/binding IDs before a release.
func ValidateAll(manifests []Manifest) error {
	codes := map[string]bool{}
	bindingIDs := map[string]bool{}
	for _, manifest := range manifests {
		if codes[manifest.Code] {
			return fmt.Errorf("duplicate plugin code %q", manifest.Code)
		}
		codes[manifest.Code] = true
		if err := manifest.Validate(); err != nil {
			return err
		}
		for _, binding := range manifest.Bindings {
			if bindingIDs[binding.ID] {
				return fmt.Errorf("duplicate binding id %q", binding.ID)
			}
			bindingIDs[binding.ID] = true
		}
	}
	return nil
}

// PlanBinding is the resolved execution order entry for one hook.
type PlanBinding struct {
	BindingID     string   `json:"binding_id"`
	Code          string   `json:"code"`
	Runtime       string   `json:"runtime"`
	Hook          string   `json:"hook"`
	Priority      int      `json:"priority"`
	TimeoutMS     int      `json:"timeout_ms"`
	FailurePolicy string   `json:"failure_policy"`
	Capabilities  []string `json:"capabilities,omitempty"`
}

// ExecutionPlan sorts bindings by (priority, code, binding id); the order is
// part of the plan hash and must not depend on map/file iteration.
func ExecutionPlan(manifests []Manifest, hook string) []PlanBinding {
	plan := []PlanBinding{}
	for _, manifest := range manifests {
		for _, binding := range manifest.Bindings {
			if binding.Hook != hook {
				continue
			}
			plan = append(plan, PlanBinding{
				BindingID: binding.ID, Code: manifest.Code, Runtime: binding.Runtime,
				Hook: binding.Hook, Priority: binding.Priority, TimeoutMS: binding.TimeoutMS,
				FailurePolicy: binding.FailurePolicy, Capabilities: binding.Capabilities,
			})
		}
	}
	sort.SliceStable(plan, func(i, j int) bool {
		if plan[i].Priority != plan[j].Priority {
			return plan[i].Priority < plan[j].Priority
		}
		if plan[i].Code != plan[j].Code {
			return plan[i].Code < plan[j].Code
		}
		return plan[i].BindingID < plan[j].BindingID
	})
	return plan
}

// PlanHash is stable for identical manifests and binding order.
func PlanHash(plan []PlanBinding) string {
	raw, _ := json.Marshal(plan)
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("%x", sum[:])
}

// SegmentHash is the cross-language hash for one contiguous Python segment.
// It uses only scalar fields and a fixed delimiter so Python can recompute it.
func SegmentHash(plan []PlanBinding) string {
	var builder strings.Builder
	for _, binding := range plan {
		fmt.Fprintf(&builder, "%s|%s|%s|%s|%d|%d|%s\n", binding.BindingID, binding.Code,
			binding.Runtime, binding.Hook, binding.Priority, binding.TimeoutMS, binding.FailurePolicy)
	}
	sum := sha256.Sum256([]byte(builder.String()))
	return fmt.Sprintf("%x", sum[:])
}

// Get returns one manifest by code.
func (r *Registry) Get(code string) (Manifest, bool) {
	for _, manifest := range r.Load() {
		if manifest.Code == code {
			return manifest, true
		}
	}
	return Manifest{}, false
}

// Entry is the effective state of one plugin for one bot.
type Entry struct {
	Enabled       bool           `json:"enabled"`
	Config        map[string]any `json:"config"`
	ConfigVersion int            `json:"config_version"`
	Runtime       string         `json:"runtime,omitempty"`
	Hooks         []string       `json:"hooks,omitempty"`
	Priority      int            `json:"priority,omitempty"`
	Platforms     []string       `json:"platforms,omitempty"`
	FailurePolicy string         `json:"failure_policy,omitempty"`
	TimeoutMS     int            `json:"timeout_ms,omitempty"`
	Bindings      []BindingSpec  `json:"bindings,omitempty"`
}

// ResolveForBot merges the stored plugin map over manifest defaults.
func (r *Registry) ResolveForBot(pluginsJSON string) map[string]Entry {
	stored := parsePlugins(pluginsJSON)
	result := map[string]Entry{}
	for _, manifest := range r.Load() {
		raw, _ := stored[manifest.Code].(map[string]any)
		if raw == nil {
			raw = map[string]any{}
		}
		config := map[string]any{}
		for key, spec := range manifest.ConfigSchema {
			config[key] = spec.Default
		}
		if storedConfig, ok := raw["config"].(map[string]any); ok {
			for key, value := range storedConfig {
				config[key] = value
			}
		}
		enabled := manifest.DefaultEnabled
		if value, ok := raw["enabled"].(bool); ok {
			enabled = value
		}
		if manifest.AlwaysOn {
			enabled = true
		}
		configVersion := manifest.ConfigVersion
		if value, ok := raw["config_version"].(float64); ok && int(value) > 0 {
			configVersion = int(value)
		} else if value, ok := raw["config_version"].(int); ok && value > 0 {
			configVersion = value
		}
		if configVersion < manifest.ConfigVersion {
			if migrated, version, err := MigrateConfig(manifest, configVersion, config); err == nil {
				config = migrated
				configVersion = version
			}
		}
		// Keep the hard ceiling even when an older bot JSON has no
		// config_version field and therefore skipped the migration above.
		if manifest.Code == "ai_concurrency" {
			config, _ = migrateAIConcurrencyV1(config)
		}
		result[manifest.Code] = Entry{
			Enabled: enabled, Config: config, ConfigVersion: configVersion,
			Runtime: manifest.Runtime, Hooks: manifest.Hooks, Priority: manifest.Priority,
			Platforms: manifest.Platforms, FailurePolicy: manifest.FailurePolicy, TimeoutMS: manifest.TimeoutMS,
			Bindings: manifest.Bindings,
		}
	}
	return result
}

// ValidateConfig coerces and bounds-checks a partial config. Unknown keys,
// wrong types and out-of-range values are rejected so a PATCH cannot silently
// drop or clamp operator input.
func (r *Registry) ValidateConfig(manifest Manifest, config map[string]any) (map[string]any, []string) {
	clean := map[string]any{}
	invalid := []string{}
	normalized, aliasOK := normalizeRetryAlias(manifest, config)
	if !aliasOK {
		return clean, []string{"max_retries"}
	}
	config = normalized
	for key, value := range config {
		spec, ok := manifest.ConfigSchema[key]
		if !ok {
			invalid = append(invalid, key)
			continue
		}
		if spec.Secret {
			text, ok := value.(string)
			if !ok {
				invalid = append(invalid, key)
				continue
			}
			clean[key] = strings.TrimSpace(text)
			continue
		}
		switch spec.Type {
		case "int":
			number, ok := toStrictInt(value)
			if !ok {
				invalid = append(invalid, key)
				continue
			}
			if (spec.Min != nil && float64(number) < *spec.Min) ||
				(spec.Max != nil && float64(number) > *spec.Max) {
				invalid = append(invalid, key)
				continue
			}
			clean[key] = number
		case "bool":
			boolean, ok := value.(bool)
			if !ok {
				invalid = append(invalid, key)
				continue
			}
			clean[key] = boolean
		case "select":
			text, ok := value.(string)
			if !ok {
				invalid = append(invalid, key)
				continue
			}
			text = strings.TrimSpace(text)
			allowed := make([]string, 0, len(spec.Options))
			for _, option := range spec.Options {
				allowed = append(allowed, fmt.Sprint(option["value"]))
			}
			if len(allowed) > 0 && !contains(allowed, text) {
				invalid = append(invalid, key)
				continue
			}
			clean[key] = text
		case "time":
			text, ok := value.(string)
			if !ok {
				invalid = append(invalid, key)
				continue
			}
			text = strings.TrimSpace(text)
			match := timeRE.FindStringSubmatch(text)
			if len(match) != 3 {
				invalid = append(invalid, key)
				continue
			}
			hour, _ := strconv.Atoi(match[1])
			minute, _ := strconv.Atoi(match[2])
			clean[key] = fmt.Sprintf("%02d:%02d", hour, minute)
		case "text", "textarea", "":
			text, ok := value.(string)
			if !ok {
				invalid = append(invalid, key)
				continue
			}
			clean[key] = text
		default:
			invalid = append(invalid, key)
		}
	}
	return clean, invalid
}

func toStrictInt(value any) (int, bool) {
	switch typed := value.(type) {
	case float64:
		if math.Trunc(typed) != typed || typed > float64(math.MaxInt32) || typed < float64(math.MinInt32) {
			return 0, false
		}
		return int(typed), true
	case int:
		return typed, true
	case int64:
		if typed > math.MaxInt32 || typed < math.MinInt32 {
			return 0, false
		}
		return int(typed), true
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil || parsed > math.MaxInt32 || parsed < math.MinInt32 {
			return 0, false
		}
		return int(parsed), true
	}
	return 0, false
}

var timeRE = regexp.MustCompile(`^([01]?\d|2[0-3]):([0-5]\d)$`)

func parsePlugins(value string) map[string]any {
	text := strings.TrimSpace(value)
	if text == "" {
		return map[string]any{}
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil || decoded == nil {
		return map[string]any{}
	}
	return decoded
}

func toInt(value any) (int, bool) {
	switch typed := value.(type) {
	case float64:
		return int(typed), true
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(typed))
		if err != nil {
			return 0, false
		}
		return parsed, true
	case bool:
		if typed {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func toBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		}
		return false
	case float64:
		return typed != 0
	case int:
		return typed != 0
	}
	return false
}

// ResolveForPlatform removes plugins that explicitly target other platforms.
// An empty platforms list means every platform.
func (r *Registry) ResolveForPlatform(pluginsJSON, platformName string) map[string]Entry {
	resolved := r.ResolveForBot(pluginsJSON)
	if platformName == "" {
		return resolved
	}
	for code, entry := range resolved {
		if len(entry.Platforms) == 0 {
			continue
		}
		supported := false
		for _, candidate := range entry.Platforms {
			if strings.EqualFold(candidate, platformName) {
				supported = true
				break
			}
		}
		if !supported {
			delete(resolved, code)
		}
	}
	return resolved
}
