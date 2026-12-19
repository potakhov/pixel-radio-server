package auth

import (
	"fmt"
	"testing"
	"time"
)

func TestPassword(t *testing.T) {
	h, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword(h, "correct horse") {
		t.Fatal("right password rejected")
	}
	if VerifyPassword(h, "correct horsE") {
		t.Fatal("wrong password accepted")
	}
	if VerifyPassword("garbage", "x") {
		t.Fatal("garbage hash accepted")
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password accepted")
	}
}

func TestToken(t *testing.T) {
	a, ha, _ := NewToken()
	b, _, _ := NewToken()
	if a == b || HashToken(a) != ha || len(ha) != 64 {
		t.Fatal("token/hash mismatch")
	}
}

func TestLimiter(t *testing.T) {
	l := NewLimiter(3, time.Minute)
	for i := 0; i < 3; i++ {
		if !l.Allow("ip") {
			t.Fatalf("attempt %d refused", i)
		}
	}
	if l.Allow("ip") {
		t.Fatal("4th attempt allowed")
	}
	if !l.Allow("other") {
		t.Fatal("other key refused")
	}
}

func TestLimiterBlockedDoesNotCount(t *testing.T) {
	l := NewLimiter(2, time.Minute)
	for i := 0; i < 5; i++ {
		if l.Blocked("name") {
			t.Fatal("blocked without attempts")
		}
	}
	l.Allow("name")
	l.Allow("name")
	if !l.Blocked("name") {
		t.Fatal("not blocked after the limit")
	}
}

func TestLimiterStaysBounded(t *testing.T) {
	l := NewLimiter(5, time.Hour) // nothing expires during the test: every key is live
	for i := 0; i < 3*maxKeys; i++ {
		l.Allow(fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255))
	}
	if n := l.Keys(); n > maxKeys {
		t.Fatalf("%d keys held, more than %d", n, maxKeys)
	}
}

func TestVerifyNobody(t *testing.T) {
	if VerifyNobody("not-a-password-of-anyone") {
		t.Fatal("VerifyNobody reported a match")
	}
}
