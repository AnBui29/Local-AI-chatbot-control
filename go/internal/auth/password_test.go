package auth

import (
	"strings"
	"testing"
)

// pythonHash was produced by CPython's hashlib.pbkdf2_hmac with the exact
// parameters apps/control_plane/auth.py uses (base64 salt and digest, 600000
// rounds, dklen=32), so the Go verification path must accept it unchanged and
// existing users keep working after the migration.
const pythonHash = "pbkdf2_sha256$600000$V9HBkg0dICKVfM6PyDQLOg==$LJDVtfFCAuGk8BWcuSdfSCk3DY7ktJgEnrdE3i3J+F0="

func TestVerifyPythonHash(t *testing.T) {
	if !VerifyPassword("SmokePass123", pythonHash) {
		t.Fatal("hash from apps/control_plane/auth.py must verify")
	}
	if VerifyPassword("SmokePass124", pythonHash) {
		t.Fatal("wrong password must not verify")
	}
	if VerifyPassword("SmokePass123", "") {
		t.Fatal("empty hash must not verify")
	}
}

func TestHashRoundTrip(t *testing.T) {
	encoded := HashPassword("mật-khẩu-thử")
	if !strings.HasPrefix(encoded, "pbkdf2_sha256$600000$") {
		t.Fatalf("unexpected format: %s", encoded)
	}
	if !VerifyPassword("mật-khẩu-thử", encoded) {
		t.Fatal("round trip failed")
	}
	if VerifyPassword("khác", encoded) {
		t.Fatal("different password verified")
	}
}

func TestVerifyRejectsMalformed(t *testing.T) {
	for _, value := range []string{
		"plaintext",
		"pbkdf2_sha256$600000$onlythree",
		"pbkdf2_sha256$abc$salt$hash",
		"bcrypt$600000$salt$hash",
	} {
		if VerifyPassword("x", value) {
			t.Fatalf("malformed hash accepted: %s", value)
		}
	}
}

func TestPasswordRules(t *testing.T) {
	if ValidPassword("") || ValidPassword("   ") {
		t.Fatal("empty password accepted")
	}
	if ValidPassword("a") || ValidPassword("password123") {
		t.Fatal("short/common password accepted")
	}
	if ValidPassword(strings.Repeat("a", PasswordMaxLength+1)) {
		t.Fatal("overlong password accepted")
	}
	for _, password := range []string{
		"Abcd-123",
		"Tour-Ba-Na-26!",
		"correct horse battery staple",
		"Mat-Khau-Moi-2026",
	} {
		if !ValidPassword(password) {
			t.Fatalf("strong password %q rejected", password)
		}
	}
}

func TestPasswordProblemReasons(t *testing.T) {
	cases := map[string]string{
		"":                       "empty",
		"   ":                    "empty",
		"short":                  "too_short",
		"Abcd-12":                "too_short",
		"password123":            "weak",
		"operator1":              "contains_username",
		"operator1-secret":       "contains_username",
		"aaaaaaaaaaaa":           "repeated",
		strings.Repeat("x", 129): "too_long",
		"Abcd-123":               "",
		"Tour-Ba-Na-26!":         "",
		"correct horse battery":  "",
	}
	for password, want := range cases {
		if got := PasswordProblem("operator1", password); got != want {
			t.Fatalf("PasswordProblem(%q) = %q, want %q", password, got, want)
		}
	}
}

func TestValidPasswordForRejectsWeakValues(t *testing.T) {
	if ValidPasswordFor("operator1", "") {
		t.Fatal("empty password accepted")
	}
	for _, password := range []string{"a", "abcd", "operator1", "password123", "vietnam123", "aaaaaaaaaaaa"} {
		if ValidPasswordFor("operator1", password) {
			t.Fatalf("weak password %q accepted", password)
		}
	}
	if !ValidPasswordFor("operator1", "Tour-Ba-Na-26!") {
		t.Fatal("strong password rejected")
	}
}

func TestUsernameRules(t *testing.T) {
	cases := []struct {
		value      string
		allowAdmin bool
		shouldPass bool
	}{
		{"admin", true, true},
		{"admin", false, false},
		{"nguyenvan1", false, true},
		{"nguyen_van", false, false}, // store.USERNAME_RE is ^[a-z0-9]{3,24}$
		{"a", false, false},
		{"UPPER", false, false},
		{"has space", false, false},
	}
	for _, testCase := range cases {
		if got := ValidUsername(testCase.value, testCase.allowAdmin); got != testCase.shouldPass {
			t.Fatalf("ValidUsername(%q, %v) = %v, want %v",
				testCase.value, testCase.allowAdmin, got, testCase.shouldPass)
		}
	}
}
