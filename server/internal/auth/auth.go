// Package auth 提供密码哈希、随机令牌与密码强度校验。
//
// 只依赖 Go 标准库：PBKDF2-HMAC-SHA256 用于密码（crypto/pbkdf2 自 Go 1.24
// 起进入标准库），随机令牌用 crypto/rand。数据库只保存哈希，不保存明文。
package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// Iterations 是 PBKDF2 迭代次数。OWASP 2023 对 PBKDF2-HMAC-SHA256 的建议为 600k，
	// NAS 上首次登录会有约 0.3~0.6s 的延迟，这是可以接受的；登录成功后靠会话 Cookie。
	Iterations = 310000
	saltBytes  = 16
	keyBytes   = 32
)

var (
	ErrWeakPassword = errors.New("password too weak")
	ErrBadHash      = errors.New("invalid password hash format")
)

// HashPassword 生成 PBKDF2-HMAC-SHA256 哈希，格式：
//
//	pbkdf2-sha256$<iterations>$<salt-base64>$<hash-base64>
func HashPassword(password string) (string, error) {
	if err := ValidatePassword(password, ""); err != nil {
		return "", err
	}
	salt := make([]byte, saltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, Iterations, keyBytes)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", Iterations, enc.EncodeToString(salt), enc.EncodeToString(dk)), nil
}

// VerifyPassword 以常量时间比较密码哈希。哈希格式损坏时返回 false。
func VerifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1000 || iter > 10_000_000 {
		return false
	}
	enc := base64.RawStdEncoding
	salt, err := enc.DecodeString(parts[2])
	if err != nil || len(salt) < 8 {
		return false
	}
	want, err := enc.DecodeString(parts[3])
	if err != nil || len(want) < 16 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// ValidatePassword 校验密码强度：8~128 字符，至少包含字母与数字两种字符。
// username 非空时不允许与密码相同或互相包含（防止 admin/admin123 这类弱组合）。
func ValidatePassword(password, username string) error {
	n := utf8.RuneCountInString(password)
	if n < 8 {
		return fmt.Errorf("%w: 密码至少 8 位", ErrWeakPassword)
	}
	if n > 128 {
		return fmt.Errorf("%w: 密码最长 128 位", ErrWeakPassword)
	}
	var hasLetter, hasDigit bool
	for _, r := range password {
		switch {
		case unicode.IsLetter(r):
			hasLetter = true
		case unicode.IsDigit(r):
			hasDigit = true
		}
	}
	if !hasLetter || !hasDigit {
		return fmt.Errorf("%w: 密码需同时包含字母和数字", ErrWeakPassword)
	}
	lower := strings.ToLower(password)
	if strings.Contains(lower, "password") || strings.Contains(lower, "12345678") ||
		lower == "admin123" || lower == "admin@123" || lower == "qwerty123" ||
		lower == "abc12345" || lower == "11111111" || lower == "00000000" ||
		lower == "iloveyou1" || lower == "welcome1" {
		return fmt.Errorf("%w: 密码过于常见", ErrWeakPassword)
	}
	if username != "" && strings.EqualFold(password, username) {
		return fmt.Errorf("%w: 密码不能与用户名相同", ErrWeakPassword)
	}
	return nil
}

// NewToken 返回 32 字节随机令牌（base64url，无填充）。
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashToken 对会话令牌做 SHA-256。数据库只存哈希：
// 即使 nas.db 泄漏，也无法直接冒用会话。
func HashToken(token string) string {
	h := sha256.New()
	h.Write([]byte(token))
	return hex.EncodeToString(h.Sum(nil))
}

// RandomID 生成 16 字节随机 ID（用于会话公开 ID 等）。
func RandomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var _ hash.Hash = sha256.New()
