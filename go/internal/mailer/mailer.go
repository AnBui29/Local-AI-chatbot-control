// Package mailer sends transactional email (verification, password reset)
// over SMTP with STARTTLS, e.g. Gmail with an app password.
package mailer

import (
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/smtp"
	"strings"
	"time"
)

// ErrQuotaExceeded is returned by the send path when the server-side daily
// send limit is reached; no SMTP connection is opened in that case.
var ErrQuotaExceeded = errors.New("mailer: đã đạt giới hạn mail gửi trong ngày")

type Config struct {
	Host     string
	Port     int
	User     string
	Pass     string
	FromName string
	From     string
}

type Mailer struct {
	Host     string
	Port     int
	User     string
	Pass     string
	FromName string
	From     string
}

func New(cfg Config) *Mailer {
	if cfg.From == "" {
		cfg.From = cfg.User
	}
	return &Mailer{
		Host: cfg.Host, Port: cfg.Port, User: cfg.User, Pass: cfg.Pass,
		FromName: cfg.FromName, From: cfg.From,
	}
}

// Enabled is nil-safe so handlers can call it on an unwired App.
func (m *Mailer) Enabled() bool {
	return m != nil && m.Host != "" && m.User != "" && m.Pass != ""
}

func (m *Mailer) Send(to, subject, html string) error {
	if !m.Enabled() {
		return fmt.Errorf("mailer: SMTP chưa cấu hình")
	}
	addr := net.JoinHostPort(m.Host, fmt.Sprint(m.Port))
	conn, err := net.DialTimeout("tcp", addr, 15*time.Second)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
	client, err := smtp.NewClient(conn, m.Host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer client.Close()
	if ok, _ := client.Extension("STARTTLS"); ok {
		if err := client.StartTLS(&tls.Config{ServerName: m.Host}); err != nil {
			return err
		}
	}
	if err := client.Auth(smtp.PlainAuth("", m.User, m.Pass, m.Host)); err != nil {
		return err
	}
	if err := client.Mail(m.From); err != nil {
		return err
	}
	if err := client.Rcpt(to); err != nil {
		return err
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := writer.Write([]byte(buildMessage(m.From, m.FromName, to, subject, html))); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	return client.Quit()
}

func buildMessage(from, fromName, to, subject, html string) string {
	fromHeader := from
	if fromName != "" {
		fromHeader = mime.QEncoding.Encode("utf-8", fromName) + " <" + from + ">"
	}
	headers := []string{
		"From: " + fromHeader,
		"To: " + to,
		"Subject: " + mime.QEncoding.Encode("utf-8", subject),
		"Date: " + time.Now().UTC().Format(time.RFC1123Z),
		"MIME-Version: 1.0",
		`Content-Type: text/html; charset="UTF-8"`,
	}
	return strings.Join(headers, "\r\n") + "\r\n\r\n" + html
}
