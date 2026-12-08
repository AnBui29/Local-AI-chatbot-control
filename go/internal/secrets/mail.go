package secrets

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const MailSecretsFile = ".mail_secrets.dpapi.json"

func (s *Store) mailPath() string { return filepath.Join(s.root, MailSecretsFile) }

// GetMailPassword returns the decrypted SMTP app password or "".
func (s *Store) GetMailPassword() string {
	s.mu.Lock()
	data, err := os.ReadFile(s.mailPath())
	s.mu.Unlock()
	if err != nil {
		return ""
	}
	var stored map[string]string
	if err := json.Unmarshal(data, &stored); err != nil {
		return ""
	}
	encoded := stored["smtp_pass"]
	if encoded == "" {
		return ""
	}
	value, err := Unprotect(encoded)
	if err != nil {
		return ""
	}
	return value
}

// SetMailPassword stores the SMTP app password DPAPI-encrypted. Empty removes it.
func (s *Store) SetMailPassword(value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored := map[string]string{}
	if data, err := os.ReadFile(s.mailPath()); err == nil {
		_ = json.Unmarshal(data, &stored)
	}
	value = strings.TrimSpace(value)
	if value == "" {
		delete(stored, "smtp_pass")
	} else {
		encoded, err := Protect(value)
		if err != nil {
			return err
		}
		stored["smtp_pass"] = encoded
	}
	raw, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	temporary := s.mailPath() + ".tmp"
	if err := os.WriteFile(temporary, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, s.mailPath())
}

// MailPasswordConfigured reports whether a password exists without decrypting.
func (s *Store) MailPasswordConfigured() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.mailPath())
	if err != nil {
		return false
	}
	var stored map[string]string
	if err := json.Unmarshal(data, &stored); err != nil {
		return false
	}
	return stored["smtp_pass"] != ""
}
