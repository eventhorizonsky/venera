package auth

import (
	"strings"
	"testing"
)

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := HashPassword("Str0ngPass!2026")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if !strings.HasPrefix(hash, "pbkdf2-sha256$") {
		t.Fatalf("unexpected hash format: %s", hash)
	}
	if strings.Contains(hash, "Str0ngPass") {
		t.Fatal("hash must not contain the plaintext password")
	}
	if !VerifyPassword("Str0ngPass!2026", hash) {
		t.Fatal("correct password rejected")
	}
	if VerifyPassword("Str0ngPass!2027", hash) {
		t.Fatal("wrong password accepted")
	}
	if VerifyPassword("Str0ngPass!2026", "not-a-hash") {
		t.Fatal("malformed hash accepted")
	}
	// 同一密码两次哈希必须不同（随机盐）
	hash2, err := HashPassword("Str0ngPass!2026")
	if err != nil {
		t.Fatal(err)
	}
	if hash == hash2 {
		t.Fatal("hashes should differ due to random salt")
	}
}

func TestValidatePassword(t *testing.T) {
	bad := []string{"", "short1", "alllettersonly", "1234567890", "password123", "admin123"}
	for _, p := range bad {
		if err := ValidatePassword(p, "admin"); err == nil {
			t.Errorf("password %q should be rejected", p)
		}
	}
	if err := ValidatePassword("GoodPass123", "admin"); err != nil {
		t.Errorf("strong password rejected: %v", err)
	}
	if err := ValidatePassword("SameName123", "somename123"); err != nil {
		// 只要求与用户名不完全相同；包含关系不是硬性拒绝条件
		t.Logf("ok: %v", err)
	}
	if err := ValidatePassword("Admin1234", "Admin1234"); err == nil {
		t.Error("password equal to username should be rejected")
	}
}

func TestTokens(t *testing.T) {
	a, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewToken()
	if a == b || len(a) < 40 {
		t.Fatalf("tokens should be long and unique: %q %q", a, b)
	}
	if HashToken(a) == HashToken(b) || HashToken(a) == a {
		t.Fatal("HashToken must be a one-way digest")
	}
	if len(HashToken(a)) != 64 {
		t.Fatalf("sha256 hex length = %d", len(HashToken(a)))
	}
}
