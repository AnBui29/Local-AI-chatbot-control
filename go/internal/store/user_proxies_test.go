package store

import (
	"path/filepath"
	"testing"
	"time"

	"botcontrolplane/internal/proxy"
)

func TestProxyPasswordRoundTrip(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "proxies.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	value := proxy.Proxy{Scheme: "http", Host: "1.2.3.4", Port: 8080, Username: "alice", Password: "secret"}
	check := proxy.CheckResult{IP: "1.2.3.4", CountryCode: "VN", CountryName: "Vietnam", LatencyMS: 120, CheckedAt: time.Now().UTC()}
	record := ProxyRecord{ID: "px1", OwnerID: "u_proxy", Label: "Proxy 1", Proxy: value, Status: "verified",
		CountryCode: check.CountryCode, CountryName: check.CountryName, ExitIP: check.IP,
		LatencyMS: check.LatencyMS, CheckedAt: check.CheckedAt.Format(jsonxTimeFormat)}
	if err := db.SaveProxy(record); err != nil {
		t.Fatalf("save proxy: %v", err)
	}
	bot := Row{"owner_id": "u_proxy", "proxy_id": "px1"}
	_, verified, ok, err := db.VerifiedProxyForBot(bot)
	if err != nil || !ok {
		t.Fatalf("verified = %v, %v", ok, err)
	}
	if verified.Password != "secret" || verified.Username != "alice" {
		t.Fatalf("verified proxy = %+v", verified)
	}

	record.Proxy.Password = ""
	if err := db.SaveProxy(record); err != nil {
		t.Fatalf("save proxy without password: %v", err)
	}
	_, verified, ok, err = db.VerifiedProxyForBot(bot)
	if err != nil || !ok || verified.Password != "secret" {
		t.Fatalf("blank password should keep the old secret: %+v, %v, %v", verified, ok, err)
	}

	record.Proxy.Username = ""
	if err := db.SaveProxy(record); err != nil {
		t.Fatalf("save proxy without credentials: %v", err)
	}
	_, verified, ok, err = db.VerifiedProxyForBot(bot)
	if err != nil || !ok || verified.Password != "" {
		t.Fatalf("cleared username should clear the password: %+v, %v, %v", verified, ok, err)
	}
}

const jsonxTimeFormat = "2006-01-02T15:04:05+00:00"
