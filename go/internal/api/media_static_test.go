package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"botcontrolplane/internal/config"
)

func TestStampAssetsReplacesExistingVersionQuery(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "styles"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app.js", filepath.Join("styles", "fluent.css")} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("/* asset */"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app := &App{Settings: &config.Settings{FrontendDir: dir}}
	html := `<link rel="stylesheet" href="/styles/fluent.css?v=old" />` +
		`<script src="/app.js?v=old"></script>`
	out := app.stampAssets(html)
	if strings.Contains(out, "?v=old") {
		t.Fatalf("old version survived: %s", out)
	}
	if !strings.Contains(out, `/styles/fluent.css?v=`) {
		t.Fatalf("fluent.css not stamped: %s", out)
	}
	if !strings.Contains(out, `/app.js?v=`) {
		t.Fatalf("app.js not stamped: %s", out)
	}
}
