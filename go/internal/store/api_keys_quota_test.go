package store

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAPIKeyQuotaIsAtomic(t *testing.T) {
	db := newStoreTestDB(t)

	var created atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := db.CreateAPIKey("u_key_owner", "key", "read", 60, 1)
			switch {
			case err == nil:
				created.Add(1)
			case errors.Is(err, ErrAPIKeyLimit):
			default:
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("unexpected create error: %v", err)
	}
	if got := created.Load(); got != 1 {
		t.Fatalf("created = %d, want exactly 1", got)
	}

	if _, err := db.CreateAPIKey("u_key_owner", "key", "read", 60, 1); !errors.Is(err, ErrAPIKeyLimit) {
		t.Fatalf("second create error = %v, want ErrAPIKeyLimit", err)
	}

	keys, err := db.ListAPIKeys("u_key_owner")
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys = %d, %v; want 1", len(keys), err)
	}
	if err := db.RevokeAPIKey("u_key_owner", asString(keys[0]["id"])); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateAPIKey("u_key_owner", "key", "read", 60, 1); err != nil {
		t.Fatalf("create after revoke: %v", err)
	}

	if _, err := db.CreateAPIKey("u_unlimited", "key", "read", 60, -1); err != nil {
		t.Fatalf("unlimited create: %v", err)
	}
	if _, err := db.CreateAPIKey("u_unlimited", "key", "read", 60, -1); err != nil {
		t.Fatalf("second unlimited create: %v", err)
	}
}
