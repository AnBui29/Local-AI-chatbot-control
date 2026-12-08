package ratelimit

import (
	"strconv"
	"testing"
	"time"
)

func TestWindowAllowsThenBlocks(t *testing.T) {
	w := NewWindow(time.Minute, 3)
	for i := 0; i < 3; i++ {
		if ok, _ := w.Allow("k"); !ok {
			t.Fatalf("hit %d blocked before the limit", i)
		}
	}
	ok, retry := w.Allow("k")
	if ok {
		t.Fatal("hit over the limit must be blocked")
	}
	if retry <= 0 {
		t.Fatal("retry duration must be positive")
	}
	if !w.Over("k") {
		t.Fatal("Over must report the key at the limit")
	}
	if w.Over("other") {
		t.Fatal("Over must not leak across keys")
	}
}

func TestWindowResetsAfterWindow(t *testing.T) {
	w := NewWindow(10*time.Millisecond, 1)
	if ok, _ := w.Allow("k"); !ok {
		t.Fatal("first hit must be allowed")
	}
	if ok, _ := w.Allow("k"); ok {
		t.Fatal("second hit must be blocked")
	}
	time.Sleep(15 * time.Millisecond)
	if ok, _ := w.Allow("k"); !ok {
		t.Fatal("window must reset after it elapses")
	}
}

func TestWindowClear(t *testing.T) {
	w := NewWindow(time.Minute, 1)
	if ok, _ := w.Allow("k"); !ok {
		t.Fatal("first hit must be allowed")
	}
	w.Clear("k")
	if ok, _ := w.Allow("k"); !ok {
		t.Fatal("cleared key must be allowed again")
	}
}

func TestWindowBoundsKeys(t *testing.T) {
	w := NewWindow(time.Minute, 1)
	for i := 0; i < MaxTrackedKeys+100; i++ {
		w.Allow(strconv.Itoa(i))
	}
	if w.Len() > MaxTrackedKeys {
		t.Fatalf("tracked keys = %d, want <= %d", w.Len(), MaxTrackedKeys)
	}
}
