package auth

import "testing"

func TestAllowWriteSlidingWindow(t *testing.T) {
	ResetWriteLimits()
	defer ResetWriteLimits()

	for index := 0; index < MaxWritesPerMinute; index++ {
		if !AllowWrite("u_write") {
			t.Fatalf("write %d blocked before the limit", index)
		}
	}
	if AllowWrite("u_write") {
		t.Fatalf("write %d must be blocked", MaxWritesPerMinute+1)
	}
	if !AllowWrite("u_other") {
		t.Fatal("one user's budget must not block another")
	}
	if !AllowWrite("") {
		t.Fatal("empty user id must stay unlimited")
	}
}
