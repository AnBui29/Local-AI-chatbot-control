package worker

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"botcontrolplane/internal/secrets"
)

// messengerGraphConfig is a read-only port of shared.messenger_graph_config
// load_config(): non-secret fields live in data/messenger-graph.json while
// secrets are DPAPI-protected in data/.messenger-graph.dpapi.json (with the
// "plain:" base64 fallback outside Windows).
type messengerGraphConfig struct {
	PageID          string
	PageAccessToken string
}

// pageAccessToken is the only field the worker needs for status and sends.
func (c messengerGraphConfig) pageAccessToken() string {
	return strings.TrimSpace(c.PageAccessToken)
}

func (c messengerGraphConfig) pageID() string {
	return strings.TrimSpace(c.PageID)
}

func readJSONFile(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil || data == nil {
		return map[string]any{}
	}
	return data
}

// unprotectText mirrors unprotect_text: a "plain:" prefix is decoded on every
// platform, otherwise DPAPI is used.
func unprotectText(encoded string) string {
	if encoded == "" {
		return ""
	}
	if strings.HasPrefix(encoded, "plain:") {
		raw, err := base64.StdEncoding.DecodeString(encoded[len("plain:"):])
		if err != nil {
			return ""
		}
		return string(raw)
	}
	value, err := secrets.Unprotect(encoded)
	if err != nil {
		return ""
	}
	return value
}

// loadMessengerGraphConfig reads the page token without ever writing files (the
// Python loader generates a missing verify token; the worker does not need it).
func loadMessengerGraphConfig(botRoot string) messengerGraphConfig {
	dataDir := filepath.Join(botRoot, "data")
	stored := readJSONFile(filepath.Join(dataDir, "messenger-graph.json"))
	secret := readJSONFile(filepath.Join(dataDir, ".messenger-graph.dpapi.json"))

	config := messengerGraphConfig{}
	config.PageID = pyStrOr(stored["page_id"])
	const field = "page_access_token"
	if value, present := secret[field]; present {
		config.PageAccessToken = unprotectText(pyStrOr(value))
	} else if value, present := stored[field]; present {
		config.PageAccessToken = pyStrOr(value)
	}
	return config
}

// messengerPageToken is the page token used by status and Graph sends. The
// Messenger config lives in the instance directory (data/bots/<instance>/data),
// not in the shared repository root.
func (w *Worker) messengerPageToken() string {
	return loadMessengerGraphConfig(w.cfg.InstanceDir).pageAccessToken()
}

func (w *Worker) messengerPageID() string {
	return loadMessengerGraphConfig(w.cfg.InstanceDir).pageID()
}
