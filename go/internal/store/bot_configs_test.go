package store

import (
	"strings"
	"testing"
)

func TestBotConfigsSeedActivateAndMirrorEdits(t *testing.T) {
	db := newStoreTestDB(t)
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, "+
		"persona, knowledge, created_at, updated_at) VALUES ('b1', 'Bot 1', 'whatsapp', 'gowa', 0, 'disabled', 'logged_out', "+
		"'bot-1', 'auth', 'thân thiện', 'chính sách cũ', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if err := db.EnsureBotConfigs("b1"); err != nil {
		t.Fatalf("EnsureBotConfigs: %v", err)
	}
	items, activeID, err := db.ListBotConfigs("b1")
	if err != nil {
		t.Fatalf("ListBotConfigs: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("config count = %d, want 3", len(items))
	}
	if activeID != "b1-cfg-1" {
		t.Fatalf("active = %q, want b1-cfg-1", activeID)
	}
	if !strings.Contains(asString(items[0]["persona_preview"]), "thân thiện") {
		t.Fatalf("config 1 did not clone persona: %#v", items[0])
	}

	persona := "giọng miền Nam"
	if _, err := db.SetBotTraining("b1", &persona, nil); err != nil {
		t.Fatalf("SetBotTraining: %v", err)
	}
	cfg1, err := db.GetBotConfig("b1", "b1-cfg-1")
	if err != nil {
		t.Fatalf("GetBotConfig 1: %v", err)
	}
	if asString(cfg1["persona"]) != persona {
		t.Fatalf("active config persona = %q, want %q", asString(cfg1["persona"]), persona)
	}

	cfg2, err := db.GetBotConfig("b1", "b1-cfg-2")
	if err != nil {
		t.Fatalf("GetBotConfig 2: %v", err)
	}
	if asString(cfg2["persona"]) != "" {
		t.Fatalf("config 2 should start empty, got %q", asString(cfg2["persona"]))
	}
	if _, err := db.ActivateBotConfig("b1", "b1-cfg-2"); err != nil {
		t.Fatalf("ActivateBotConfig: %v", err)
	}
	bot, err := db.GetBotRaw("b1")
	if err != nil {
		t.Fatalf("GetBotRaw: %v", err)
	}
	if asString(bot["persona"]) != "" {
		t.Fatalf("bot persona after switching to empty config = %q", asString(bot["persona"]))
	}
	if asString(bot["active_config_id"]) != "b1-cfg-2" {
		t.Fatalf("active_config_id = %q", asString(bot["active_config_id"]))
	}

	persona2 := "ngắn gọn"
	knowledge2 := "chỉ trả lời trong giờ làm"
	if _, err := db.SetBotTraining("b1", &persona2, &knowledge2); err != nil {
		t.Fatalf("SetBotTraining active 2: %v", err)
	}
	cfg2, _ = db.GetBotConfig("b1", "b1-cfg-2")
	if asString(cfg2["persona"]) != persona2 || asString(cfg2["knowledge"]) != knowledge2 {
		t.Fatalf("config 2 was not mirrored: %#v", cfg2)
	}
	cfg1, _ = db.GetBotConfig("b1", "b1-cfg-1")
	if asString(cfg1["persona"]) != persona {
		t.Fatalf("inactive config 1 changed unexpectedly: %#v", cfg1)
	}

	enabled := true
	if _, err := db.SetBotPlugin("b1", "reply_suggestions", &enabled, nil); err != nil {
		t.Fatalf("SetBotPlugin: %v", err)
	}
	cfg2, _ = db.GetBotConfig("b1", "b1-cfg-2")
	if !strings.Contains(asString(cfg2["plugins_json"]), "reply_suggestions") {
		t.Fatalf("plugin edit was not mirrored to active config: %s", asString(cfg2["plugins_json"]))
	}
	cfg1, _ = db.GetBotConfig("b1", "b1-cfg-1")
	if strings.Contains(asString(cfg1["plugins_json"]), "reply_suggestions") {
		t.Fatalf("plugin edit leaked into inactive config: %s", asString(cfg1["plugins_json"]))
	}

	if _, err := db.RenameBotConfig("b1", "b1-cfg-2", "Chăm sóc khách cũ"); err != nil {
		t.Fatalf("RenameBotConfig: %v", err)
	}
	cfg2, _ = db.GetBotConfig("b1", "b1-cfg-2")
	if asString(cfg2["name"]) != "Chăm sóc khách cũ" {
		t.Fatalf("rename not persisted: %#v", cfg2)
	}
}

func TestCopyBotConfigSingleAndAll(t *testing.T) {
	db := newStoreTestDB(t)
	now := Now()
	if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, created_at, updated_at) "+
		"VALUES ('u1', 'owner', 'Owner', 'x', 'admin', ?, ?)", now, now); err != nil {
		t.Fatalf("insert owner: %v", err)
	}
	for _, bot := range [][2]string{{"b1", "u1"}, {"b2", "u1"}} {
		if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
			"instance_id, auth_dir, owner_id, created_at, updated_at) VALUES (?, ?, 'whatsapp', 'gowa', 0, "+
			"'disabled', 'logged_out', ?, 'auth', ?, ?, ?)",
			bot[0], bot[0], bot[0]+"-instance", bot[1], now, now); err != nil {
			t.Fatalf("insert bot %s: %v", bot[0], err)
		}
	}
	if err := db.EnsureBotConfigs("b1"); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureBotConfigs("b2"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE bot_configs SET name = 'Bán hàng', persona = 'thân thiện', knowledge = 'giá tour', "+
		"plugins_json = ? WHERE id = 'b1-cfg-1'",
		`{"send_image":{"enabled":true,"config":{"max_images":3}}}`); err != nil {
		t.Fatalf("seed source config: %v", err)
	}

	// Copy into an empty slot.
	row, err := db.CopyBotConfig("b1", "b1-cfg-1", "b2", 2, true)
	if err != nil {
		t.Fatalf("copy single: %v", err)
	}
	if asString(row["name"]) != "Bán hàng" || asString(row["persona"]) != "thân thiện" {
		t.Fatalf("copied row = %#v", row)
	}

	// Overwrite the target's active slot (slot 1) and mirror the bot row.
	before, _ := db.GetBotRaw("b2")
	beforeRevision := asInt(before["plugins_revision"])
	items, err := db.CopyAllBotConfigs("b1", "b2", false)
	if err != nil {
		t.Fatalf("copy all: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("copy all returned %d rows", len(items))
	}
	cfg1, _ := db.GetBotConfig("b2", "b2-cfg-1")
	if asString(cfg1["persona"]) != "thân thiện" {
		t.Fatalf("slot 1 was not overwritten: %#v", cfg1)
	}
	if asString(cfg1["name"]) != "Cấu hình 1" {
		t.Fatalf("copyNames=false changed the target name: %#v", cfg1)
	}
	after, _ := db.GetBotRaw("b2")
	if asInt(after["plugins_revision"]) <= beforeRevision {
		t.Fatalf("plugins_revision did not increase: %d -> %d", beforeRevision, asInt(after["plugins_revision"]))
	}
	if asString(after["persona"]) != "thân thiện" {
		t.Fatalf("active config was not mirrored to bots: %#v", after)
	}
	if asString(after["active_config_id"]) != "b2-cfg-1" {
		t.Fatalf("active config changed unexpectedly: %#v", after)
	}

	if _, err := db.CopyBotConfig("b1", "b1-cfg-1", "b2", 4, false); err != ErrBotConfigSlot {
		t.Fatalf("invalid slot error = %v", err)
	}
}

func TestConfigHasData(t *testing.T) {
	if ConfigHasData(Row{"persona": "", "knowledge": "", "plugins_json": "{}"}) {
		t.Fatal("empty config must not count as data")
	}
	if !ConfigHasData(Row{"persona": "x", "plugins_json": "{}"}) {
		t.Fatal("persona must count as data")
	}
	if !ConfigHasData(Row{"persona": "", "plugins_json": `{"send_image":{"enabled":true}}`}) {
		t.Fatal("enabled plugin must count as data")
	}
}
