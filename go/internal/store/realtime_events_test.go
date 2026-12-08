package store

import "testing"

func TestRealtimeEventsAppendReplayAndPrune(t *testing.T) {
	db := newIntakeBot(t)
	if err := db.AppendRealtimeEvent(1, "e1", "b1", "message.received", "info", `{"n":1}`, 1000); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendRealtimeEvent(2, "e2", "", "system.recovered", "warning", `{"n":2}`, 2000); err != nil {
		t.Fatal(err)
	}
	rows, err := db.RealtimeEventsAfter(0, 10)
	if err != nil || len(rows) != 2 || rows[0].Seq != 1 || rows[1].Event != "system.recovered" {
		t.Fatalf("after 0 = %#v/%v", rows, err)
	}
	rows, err = db.RealtimeEventsAfter(1, 10)
	if err != nil || len(rows) != 1 || rows[0].EventID != "e2" {
		t.Fatalf("after 1 = %#v/%v", rows, err)
	}
	if seq, _ := db.OldestRealtimeEventSeq(); seq != 1 {
		t.Fatalf("oldest = %d", seq)
	}
	if seq, _ := db.MaxRealtimeEventSeq(); seq != 2 {
		t.Fatalf("max = %d", seq)
	}
	if removed, err := db.PruneRealtimeEvents(1500, 0); err != nil || removed != 1 {
		t.Fatalf("prune old = %d/%v", removed, err)
	}
	if seq, _ := db.OldestRealtimeEventSeq(); seq != 2 {
		t.Fatalf("oldest after prune = %d", seq)
	}
	if err := db.AppendRealtimeEvent(3, "e3", "b1", "message.received", "info", `{}`, 3000); err != nil {
		t.Fatal(err)
	}
	if removed, err := db.PruneRealtimeEvents(0, 1); err != nil || removed != 1 {
		t.Fatalf("prune rows = %d/%v", removed, err)
	}
	if seq, _ := db.OldestRealtimeEventSeq(); seq != 3 {
		t.Fatalf("oldest after row cap = %d", seq)
	}
	latest, err := db.LatestRealtimeEvents(1)
	if err != nil || len(latest) != 1 || latest[0].Seq != 3 {
		t.Fatalf("latest = %#v/%v", latest, err)
	}
}
