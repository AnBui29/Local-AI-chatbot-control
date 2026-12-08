package api

import (
	"net/http"
	"path/filepath"
	"testing"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/proxy"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

func newProxyCheckTestApp(t *testing.T) (*App, *store.DB) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "proxy-check.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	app := &App{
		Settings: &config.Settings{Root: root, BotsDir: filepath.Join(root, "bots")},
		DB:       db,
		Secrets:  secrets.New(root),
	}
	return app, db
}

func TestCheckMyProxyRejectsUnknownAndForeignProxy(t *testing.T) {
	app, db := newProxyCheckTestApp(t)

	_, c := testCtx(t, app, http.MethodPost, "/api/me/proxies/px_missing/check", nil)
	c.R.SetPathValue("proxy_id", "px_missing")
	if apiErr := app.checkMyProxy(c); apiErr == nil || apiErr.Spec.Code != "PROXY_NOT_FOUND" {
		t.Fatalf("missing proxy error = %+v, want PROXY_NOT_FOUND", apiErr)
	}

	if err := db.SaveProxy(store.ProxyRecord{
		ID:      "px_other",
		OwnerID: "u2",
		Label:   "Other",
		Proxy:   proxy.Proxy{Scheme: "http", Host: "1.2.3.4", Port: 8080},
		Status:  "verified",
	}); err != nil {
		t.Fatalf("SaveProxy: %v", err)
	}
	c.R.SetPathValue("proxy_id", "px_other")
	if apiErr := app.checkMyProxy(c); apiErr == nil || apiErr.Spec.Code != "PROXY_NOT_FOUND" {
		t.Fatalf("foreign proxy error = %+v, want PROXY_NOT_FOUND", apiErr)
	}
}
