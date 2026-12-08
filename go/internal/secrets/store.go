// Package secrets reads and writes the per-machine secret store.
package secrets

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	WebSecretsFile    = ".web_secrets.dpapi.json"
	ProvidersFile     = ".ai_providers.dpapi.json"
	PluginSecretsFile = ".plugin_secrets.dpapi.json"
)

var WebhookSecretKeys = map[string]string{
	"zalo":      "zalo_webhook_secret",
	"messenger": "messenger_app_secret",
	"whatsapp":  "whatsapp_bridge_token",
}

type Store struct {
	root string
	mu   sync.Mutex
}

func New(root string) *Store { return &Store{root: root} }

func (s *Store) webPath() string { return filepath.Join(s.root, WebSecretsFile) }

func (s *Store) read() map[string]map[string]string {
	out := map[string]map[string]string{}
	data, err := os.ReadFile(s.webPath())
	if err != nil {
		return out
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return map[string]map[string]string{}
	}
	return out
}

func (s *Store) write(data map[string]map[string]string) error {
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	temporary := s.webPath() + ".tmp"
	if err := os.WriteFile(temporary, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, s.webPath())
}

func (s *Store) GetWebhookSecret(instanceID, platform string) string {
	field, ok := WebhookSecretKeys[platform]
	if !ok {
		return ""
	}
	s.mu.Lock()
	data := s.read()
	s.mu.Unlock()
	encoded := data[instanceID][field]
	if encoded == "" {
		return ""
	}
	value, err := Unprotect(encoded)
	if err != nil {
		return ""
	}
	return value
}

func (s *Store) SetWebhookSecret(instanceID, platform, value string) error {
	field, ok := WebhookSecretKeys[platform]
	if !ok {
		return os.ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data := s.read()
	bucket := data[instanceID]
	if bucket == nil {
		bucket = map[string]string{}
		data[instanceID] = bucket
	}
	if value == "" {
		delete(bucket, field)
	} else {
		encoded, err := Protect(value)
		if err != nil {
			return err
		}
		bucket[field] = encoded
	}
	return s.write(data)
}

// ZaloBotTokenField is the per-instance secret that stores the Zalo Bot API
// token used by the HTTPS polling mode.
const ZaloBotTokenField = "zalo_bot_token"

// GetInstanceSecret reads a per-instance secret from the web secret bucket.
func (s *Store) GetInstanceSecret(instanceID, field string) string {
	if instanceID == "" || field == "" {
		return ""
	}
	s.mu.Lock()
	data := s.read()
	s.mu.Unlock()
	encoded := data[instanceID][field]
	if encoded == "" {
		return ""
	}
	value, err := Unprotect(encoded)
	if err != nil {
		return ""
	}
	return value
}

// SetInstanceSecret stores or removes a per-instance secret.
func (s *Store) SetInstanceSecret(instanceID, field, value string) error {
	if instanceID == "" || field == "" {
		return os.ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data := s.read()
	bucket := data[instanceID]
	if bucket == nil {
		bucket = map[string]string{}
		data[instanceID] = bucket
	}
	value = strings.TrimSpace(value)
	if value == "" {
		delete(bucket, field)
		if len(bucket) == 0 {
			delete(data, instanceID)
		}
	} else {
		encoded, err := Protect(value)
		if err != nil {
			return err
		}
		bucket[field] = encoded
	}
	return s.write(data)
}

func (s *Store) InstanceSecretConfigured(instanceID, field string) bool {
	if instanceID == "" || field == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read()[instanceID][field] != ""
}

// ProtectPlain is the non-Windows fallback format used by the Python store.
func ProtectPlain(value string) string {
	if isWindows() {
		return ""
	}
	return "plain:" + base64.StdEncoding.EncodeToString([]byte(value))
}

// The system-wide Meta app secrets live in the same web secrets file under a
// reserved instance bucket, so they survive restarts like the per-bot secrets.
const facebookAppBucket = "__facebook_app__"

func (s *Store) facebookAppValue(field string) string {
	s.mu.Lock()
	data := s.read()
	s.mu.Unlock()
	encoded := data[facebookAppBucket][field]
	if encoded == "" {
		return ""
	}
	value, err := Unprotect(encoded)
	if err != nil {
		return ""
	}
	return value
}

func (s *Store) setFacebookAppValue(field, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data := s.read()
	bucket := data[facebookAppBucket]
	if bucket == nil {
		bucket = map[string]string{}
		data[facebookAppBucket] = bucket
	}
	value = strings.TrimSpace(value)
	if value == "" {
		delete(bucket, field)
		if len(bucket) == 0 {
			delete(data, facebookAppBucket)
		}
	} else {
		encoded, err := Protect(value)
		if err != nil {
			return err
		}
		bucket[field] = encoded
	}
	return s.write(data)
}

func (s *Store) GetFacebookAppSecret() string { return s.facebookAppValue("app_secret") }

func (s *Store) SetFacebookAppSecret(value string) error {
	return s.setFacebookAppValue("app_secret", value)
}

func (s *Store) GetFacebookAdminToken() string { return s.facebookAppValue("admin_token") }

func (s *Store) SetFacebookAdminToken(value string) error {
	return s.setFacebookAppValue("admin_token", value)
}

func (s *Store) pluginPath() string { return filepath.Join(s.root, PluginSecretsFile) }

func (s *Store) readPlugins() map[string]map[string]map[string]string {
	out := map[string]map[string]map[string]string{}
	data, err := os.ReadFile(s.pluginPath())
	if err != nil {
		return out
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return map[string]map[string]map[string]string{}
	}
	return out
}

func (s *Store) writePlugins(data map[string]map[string]map[string]string) error {
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	temporary := s.pluginPath() + ".tmp"
	if err := os.WriteFile(temporary, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, s.pluginPath())
}

// GetPluginSecret returns the decrypted plugin capability or "".
func (s *Store) GetPluginSecret(botID, code, key string) string {
	s.mu.Lock()
	data := s.readPlugins()
	s.mu.Unlock()
	encoded := data[botID][code][key]
	if encoded == "" {
		return ""
	}
	value, err := Unprotect(encoded)
	if err != nil {
		return ""
	}
	return value
}

// SetPluginSecret stores a DPAPI-protected plugin capability. Empty removes it.
func (s *Store) SetPluginSecret(botID, code, key, value string) error {
	if botID == "" || code == "" || key == "" {
		return os.ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data := s.readPlugins()
	bucket := data[botID]
	if bucket == nil {
		bucket = map[string]map[string]string{}
		data[botID] = bucket
	}
	plugin := bucket[code]
	if plugin == nil {
		plugin = map[string]string{}
		bucket[code] = plugin
	}
	value = strings.TrimSpace(value)
	if value == "" {
		delete(plugin, key)
		if len(plugin) == 0 {
			delete(bucket, code)
		}
		if len(bucket) == 0 {
			delete(data, botID)
		}
	} else {
		encoded, err := Protect(value)
		if err != nil {
			return err
		}
		plugin[key] = encoded
	}
	return s.writePlugins(data)
}

// PluginSecretConfigured reports whether a capability exists without decrypting.
func (s *Store) PluginSecretConfigured(botID, code, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readPlugins()[botID][code][key] != ""
}
