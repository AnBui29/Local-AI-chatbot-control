package api

import "testing"

func TestAuthBootstrapPathsUseAPIBudget(t *testing.T) {
	limits := newRequestLimits()
	cases := []string{
		"/api/auth/session",
	}
	for _, path := range cases {
		if got := limits.bucket(path, false); got != limits.api {
			t.Fatalf("%s bucket = %p, want API bucket %p", path, got, limits.api)
		}
	}
	for _, attack := range []bool{false, true} {
		if got := limits.bucket("/api/auth/login", attack); got != limits.loginIP {
			t.Fatalf("login bucket (defense mode %t) = %p, want %p", attack, got, limits.loginIP)
		}
	}
	if got := limits.bucket("/api/auth/setup", false); got != limits.auth {
		t.Fatalf("setup bucket = %p, want auth bucket %p", got, limits.auth)
	}
	if got := limits.bucket("/api/auth/setup", true); got != limits.authAtk {
		t.Fatalf("attack setup bucket = %p, want auth attack bucket %p", got, limits.authAtk)
	}
}
