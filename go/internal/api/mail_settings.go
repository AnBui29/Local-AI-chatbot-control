package api

import (
	"errors"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/mailer"
	"botcontrolplane/internal/store"
)

const defaultMailDailyLimit = 100

// mailService resolves the SMTP configuration at send time: the admin-managed
// DB row (password DPAPI-encrypted in the secrets store) wins over the env
// bootstrap. The daily quota is enforced here, server-side, before any SMTP
// connection is opened.
type mailService struct {
	app *App
	mu  sync.Mutex
	cfg *mailRuntimeConfig
}

type mailRuntimeConfig struct {
	mailer.Config
	DailyLimit int
}

func (s *mailService) config() mailRuntimeConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg != nil {
		return *s.cfg
	}
	cfg := mailRuntimeConfig{
		Config:     mailer.Config{Host: "smtp.gmail.com", Port: 587},
		DailyLimit: defaultMailDailyLimit,
	}
	if s.app.Settings != nil {
		if s.app.Settings.SMTPHost != "" {
			cfg.Host = s.app.Settings.SMTPHost
		}
		if s.app.Settings.SMTPPort > 0 {
			cfg.Port = s.app.Settings.SMTPPort
		}
		cfg.User = s.app.Settings.SMTPUser
		cfg.Pass = s.app.Settings.SMTPPass
		cfg.From = s.app.Settings.MailFrom
	}
	if row, found, err := s.app.DB.GetMailSettings(); err == nil && found {
		cfg.Host = row.SMTPHost
		cfg.Port = row.SMTPPort
		cfg.User = row.SMTPUser
		cfg.FromName = row.FromName
		cfg.From = row.MailFrom
		cfg.DailyLimit = row.DailyLimit
		cfg.Pass = ""
		if s.app.Secrets != nil {
			cfg.Pass = s.app.Secrets.GetMailPassword()
		}
	}
	s.cfg = &cfg
	return cfg
}

func (s *mailService) refresh() {
	s.mu.Lock()
	s.cfg = nil
	s.mu.Unlock()
}

func (s *mailService) Enabled() bool {
	cfg := s.config()
	return cfg.Host != "" && cfg.User != "" && cfg.Pass != ""
}

func (s *mailService) Send(to, subject, html string) error {
	cfg := s.config()
	if cfg.Host == "" || cfg.User == "" || cfg.Pass == "" {
		return errors.New("mailer: SMTP chưa cấu hình")
	}
	day := store.MailDay(time.Now())
	ok, err := s.app.DB.ReserveMailSlot(day, cfg.DailyLimit)
	if err != nil {
		return err
	}
	if !ok {
		return mailer.ErrQuotaExceeded
	}
	return mailer.New(cfg.Config).Send(to, subject, html)
}

// mailSettingsView is the admin-only projection. The app password is never
// included; only a masked hint proves it exists.
func (a *App) mailSettingsView() (map[string]any, error) {
	host, port := "smtp.gmail.com", 587
	user, fromName, from, pass := "", "", "", ""
	limit := defaultMailDailyLimit
	source := "env"
	if a.Settings != nil {
		if a.Settings.SMTPHost != "" {
			host = a.Settings.SMTPHost
		}
		if a.Settings.SMTPPort > 0 {
			port = a.Settings.SMTPPort
		}
		user, from, pass = a.Settings.SMTPUser, a.Settings.MailFrom, a.Settings.SMTPPass
	}
	row, found, err := a.DB.GetMailSettings()
	if err != nil {
		return nil, err
	}
	if found {
		source = "db"
		host, port, user = row.SMTPHost, row.SMTPPort, row.SMTPUser
		fromName, from, limit = row.FromName, row.MailFrom, row.DailyLimit
		pass = ""
		if a.Secrets != nil {
			pass = a.Secrets.GetMailPassword()
		}
	}
	hint := ""
	if len(pass) > 4 {
		hint = "••••" + pass[len(pass)-4:]
	}
	sent, err := a.DB.MailSentToday(store.MailDay(time.Now()))
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"smtp_host":     host,
		"smtp_port":     port,
		"smtp_user":     user,
		"from_name":     fromName,
		"mail_from":     from,
		"daily_limit":   limit,
		"has_password":  pass != "",
		"password_hint": hint,
		"enabled":       host != "" && user != "" && pass != "",
		"sent_today":    sent,
		"source":        source,
	}, nil
}

func (a *App) getMailSettings(c *Ctx) *apierr.Error {
	view, err := a.mailSettingsView()
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(view)
}

func (a *App) putMailSettings(c *Ctx) *apierr.Error {
	payload := c.Body()
	base := store.MailSettings{SMTPHost: "smtp.gmail.com", SMTPPort: 587, DailyLimit: defaultMailDailyLimit}
	if a.Settings != nil {
		if a.Settings.SMTPHost != "" {
			base.SMTPHost = a.Settings.SMTPHost
		}
		if a.Settings.SMTPPort > 0 {
			base.SMTPPort = a.Settings.SMTPPort
		}
		base.SMTPUser = a.Settings.SMTPUser
		base.MailFrom = a.Settings.MailFrom
	}
	if row, found, err := a.DB.GetMailSettings(); err != nil {
		return apierr.Unexpected(err)
	} else if found {
		base = row
	}
	if value := strings.TrimSpace(firstString(payload, "smtp_host")); value != "" {
		base.SMTPHost = value
	}
	if _, ok := payload["smtp_port"]; ok {
		port := asInt(payload["smtp_port"])
		if port < 1 || port > 65535 {
			return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "smtp_port"})
		}
		base.SMTPPort = port
	}
	if _, ok := payload["smtp_user"]; ok {
		user := auth.NormalizeEmail(asString(payload["smtp_user"]))
		if user != "" && !auth.ValidEmail(user) {
			return apierr.Raise("EMAIL_INVALID", nil)
		}
		base.SMTPUser = user
	}
	if _, ok := payload["from_name"]; ok {
		name := strings.TrimSpace(asString(payload["from_name"]))
		if len([]rune(name)) > 80 {
			name = string([]rune(name)[:80])
		}
		base.FromName = name
	}
	if _, ok := payload["mail_from"]; ok {
		from := auth.NormalizeEmail(asString(payload["mail_from"]))
		if from != "" && !auth.ValidEmail(from) {
			return apierr.Raise("EMAIL_INVALID", nil)
		}
		base.MailFrom = from
	}
	if _, ok := payload["daily_limit"]; ok {
		limit := asInt(payload["daily_limit"])
		if limit < 1 || limit > 5000 {
			return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "daily_limit"})
		}
		base.DailyLimit = limit
	}
	if value := strings.TrimSpace(asString(payload["smtp_pass"])); value != "" {
		if a.Secrets == nil {
			return apierr.Raise("INTERNAL_ERROR", nil)
		}
		if err := a.Secrets.SetMailPassword(value); err != nil {
			return apierr.Unexpected(err)
		}
	}
	if err := a.DB.SaveMailSettings(base); err != nil {
		return apierr.Unexpected(err)
	}
	if service, ok := a.Mailer.(*mailService); ok {
		service.refresh()
	}
	a.audit("mail.settings_updated", "Cập nhật cấu hình gửi mail (SMTP).", "")
	view, err := a.mailSettingsView()
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(view)
}
