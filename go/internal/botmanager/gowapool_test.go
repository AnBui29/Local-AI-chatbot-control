package botmanager

import (
	"fmt"
	"path/filepath"
	"testing"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/proxy"
	"botcontrolplane/internal/store"
)

func TestGOWAPoolIsKeyedByProxy(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "pool.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	settings := &config.Settings{
		GOWADataDir: filepath.Join(t.TempDir(), "gowa"),
		GOWAURL:     "http://127.0.0.1:3001",
	}
	pool := NewGOWAPool(settings, db)
	value := proxy.Proxy{Scheme: "http", Host: "1.2.3.4", Port: 8080}

	if _, apiErr := pool.ForProxy("", value); apiErr == nil || apiErr.Spec.Code != "PROXY_REQUIRED" {
		t.Fatalf("ForProxy without id = %+v, want PROXY_REQUIRED", apiErr)
	}

	first, apiErr := pool.ForProxy("px1", value)
	if apiErr != nil {
		t.Fatalf("ForProxy: %v", apiErr)
	}
	second, apiErr := pool.ForProxy("px1", value)
	if apiErr != nil {
		t.Fatalf("ForProxy again: %v", apiErr)
	}
	if first != second {
		t.Fatalf("same proxy got two different GOWA servers")
	}
	instance, found, err := db.GetGOWAInstance("px1")
	if err != nil || !found {
		t.Fatalf("instance = %+v, found=%v, err=%v", instance, found, err)
	}
	if instance.Port <= 0 || instance.DataDir == "" {
		t.Fatalf("instance = %+v", instance)
	}
	if want := fmt.Sprintf("http://127.0.0.1:%d", instance.Port); first.baseURL != want {
		t.Fatalf("baseURL = %q, want %q", first.baseURL, want)
	}
	if first.dataDir != instance.DataDir {
		t.Fatalf("dataDir = %q, want %q", first.dataDir, instance.DataDir)
	}

	other, apiErr := pool.ForProxy("px2", value)
	if apiErr != nil {
		t.Fatalf("ForProxy other: %v", apiErr)
	}
	if other == first {
		t.Fatalf("different proxies shared one GOWA server")
	}
}
