// Package auth hashes passwords (argon2id), mints session tokens and rate-limits logins.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

// argon2id parameters (OWASP's 2024 baseline is m=19 MiB, t=2; we can afford more).
const (
	memKiB  = 64 * 1024
	time_   = 3
	threads = 2
	keyLen  = 32
	saltLen = 16
)

// HashPassword returns a self-describing argon2id hash.
func HashPassword(pw string) (string, error) {
	if len(pw) < 8 {
		return "", errors.New("password must be at least 8 characters")
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(pw), salt, time_, memKiB, threads, keyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", memKiB, time_, threads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// VerifyPassword checks pw against a hash from HashPassword.
var (
	dummyOnce sync.Once
	dummyHash string
)

// VerifyNobody does the work of VerifyPassword for an account name that doesn't exist, so a wrong name takes as
// long to refuse as a wrong password and the timing doesn't tell which names exist. It always reports false.
func VerifyNobody(pw string) bool {
	dummyOnce.Do(func() { dummyHash, _ = HashPassword("not-a-password-of-anyone") })
	VerifyPassword(dummyHash, pw)
	return false
}

func VerifyPassword(hash, pw string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 5 || parts[0] != "argon2id" {
		return false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[2], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	b64 := base64.RawStdEncoding
	salt, err1 := b64.DecodeString(parts[3])
	want, err2 := b64.DecodeString(parts[4])
	if err1 != nil || err2 != nil {
		return false
	}
	got := argon2.IDKey([]byte(pw), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// NewToken returns a random session token and the hash to store for it.
func NewToken() (token, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, HashToken(token), nil
}

// HashToken is what the database stores for a token (a leaked DB doesn't leak sessions).
func HashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// Limiter allows a few attempts per key (client IP) per window.
type Limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
}

// NewLimiter allows max attempts per window per key.
func NewLimiter(max int, window time.Duration) *Limiter {
	return &Limiter{max: max, window: window, hits: map[string][]time.Time{}}
}

// maxKeys bounds a limiter's memory under a spray of addresses or names: past it, expired keys go first, then
// arbitrary ones (a sprayer spread that wide is already past what a per-key limit can stop).
const maxKeys = 10000

// Allow records an attempt and reports whether it is within the limit.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	h := l.live(key, now)
	if len(h) >= l.max {
		l.hits[key] = h
		return false
	}
	l.hits[key] = append(h, now)
	l.bound(now)
	return true
}

// Blocked reports whether key is over the limit, without counting an attempt.
func (l *Limiter) Blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.live(key, time.Now())) >= l.max
}

// live is key's attempts still inside the window.
func (l *Limiter) live(key string, now time.Time) []time.Time {
	h := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if now.Sub(t) < l.window {
			h = append(h, t)
		}
	}
	return h
}

func (l *Limiter) bound(now time.Time) {
	if len(l.hits) <= maxKeys {
		return
	}
	for k, v := range l.hits {
		if len(v) == 0 || now.Sub(v[len(v)-1]) >= l.window {
			delete(l.hits, k)
		}
	}
	for k := range l.hits {
		if len(l.hits) <= maxKeys {
			break
		}
		delete(l.hits, k)
	}
}

// Keys is how many keys the limiter holds (for tests).
func (l *Limiter) Keys() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.hits)
}
