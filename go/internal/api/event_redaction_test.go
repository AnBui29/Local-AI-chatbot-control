package api

import (
	"testing"

	"botcontrolplane/internal/store"
)

func TestPublicBotHidesWorkerPortFromUsers(t *testing.T) {
	app := &App{}
	bot := store.Row{"id": "b1", "worker_port": 5010}
	if _, ok := app.publicBot(bot, true)["worker_port"]; !ok {
		t.Fatal("admin view should keep worker_port")
	}
	if _, ok := app.publicBot(bot, false)["worker_port"]; ok {
		t.Fatal("user view must not include worker_port")
	}
}

func TestRedactEventPorts(t *testing.T) {
	items := []store.Row{
		{"type": "bot.worker_started", "description": "Đã spawn worker cho instance test-zalo-01 trên cổng 5010."},
		{"type": "bot.worker_exited", "description": "Worker test-zalo-01 đã dừng theo yêu cầu."},
	}
	redactEventPorts(items)
	if got := asString(items[0]["description"]); got != "Đã spawn worker cho instance test-zalo-01." {
		t.Fatalf("port not redacted: %q", got)
	}
	if got := asString(items[1]["description"]); got != "Worker test-zalo-01 đã dừng theo yêu cầu." {
		t.Fatalf("unrelated description changed: %q", got)
	}
}
