package store

import (
	"path/filepath"
	"testing"
	"time"
)

// TestClaimOutboundMessageLeasesOnce reproduces the duplicate-send race: two
// sender workers used to both "win" the pending->pending CAS and send twice.
func TestClaimOutboundMessageLeasesOnce(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "lease.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot 1', 'whatsapp', 'gowa', 1, 'running', 'connected', 'inst-1', 'auth', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'ct1', 'whatsapp', 'open')"); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, send_status, created_at) "+
		"VALUES ('m1', 'c1', 'outbound', 'bot', 'text', 'pending', ?)", now); err != nil {
		t.Fatalf("insert message: %v", err)
	}

	first, err := db.ClaimOutboundMessage("m1", 60)
	if err != nil || !first {
		t.Fatalf("first claim = %v, %v; want true", first, err)
	}
	second, err := db.ClaimOutboundMessage("m1", 60)
	if err != nil {
		t.Fatalf("second claim: %v", err)
	}
	if second {
		t.Fatal("second claim won a live lease: duplicate send possible")
	}

	// An expired lease must be reclaimable after a crash.
	expired := time.Now().UTC().Add(-time.Minute).Format("2006-01-02T15:04:05+00:00")
	if _, err := db.Exec("UPDATE messages SET send_lease_until = ? WHERE id = 'm1'", expired); err != nil {
		t.Fatalf("expire lease: %v", err)
	}
	if reclaimed, err := db.ClaimOutboundMessage("m1", 60); err != nil || !reclaimed {
		t.Fatalf("reclaim = %v, %v; want true after expiry", reclaimed, err)
	}
}
