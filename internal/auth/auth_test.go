package auth

import (
	"testing"
	"time"
)

// Test vectors from RFC 6238, appendix B, cut to 6 digits.
func TestTOTP(t *testing.T) {
	key := []byte("12345678901234567890")
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 20000000000: "353130"} {
		if got := totpCode(key, at/30); got != want {
			t.Errorf("at %d: got %s, want %s", at, got, want)
		}
	}
	now := time.Unix(1111111109, 0)
	step, ok := totpMatch(key, "081804", now, 0)
	if !ok {
		t.Fatal("the current code was refused")
	}
	if _, ok := totpMatch(key, "081804", now, step); ok {
		t.Error("a code worked twice")
	}
	if _, ok := totpMatch(key, "081804", now.Add(2*time.Minute), 0); ok {
		t.Error("an old code worked")
	}
}

func TestThrottle(t *testing.T) {
	th := newThrottle()
	now := time.Now()
	th.now = func() time.Time { return now }
	for i := range freeTries {
		if d := th.begin("192.0.2.1"); d != 0 {
			t.Fatalf("try %d had to wait %s", i+1, d)
		}
	}
	if d := th.begin("192.0.2.1"); d != firstWait {
		t.Errorf("wait is %s", d)
	}
	if d := th.begin("192.0.2.2"); d != 0 {
		t.Error("another address was held up too")
	}
	now = now.Add(firstWait)
	th.begin("192.0.2.1")
	if d := th.begin("192.0.2.1"); d != 2*firstWait {
		t.Errorf("second wait is %s", d)
	}
	for range 40 {
		now = now.Add(maxWait)
		th.begin("192.0.2.1")
	}
	if d := th.begin("192.0.2.1"); d != maxWait {
		t.Errorf("the wait grew to %s", d)
	}
	if bucket("2001:db8::1") != bucket("2001:db8::ffff") || bucket("::ffff:192.0.2.1") != "192.0.2.1" {
		t.Error("addresses are grouped wrongly")
	}
}

func TestPassword(t *testing.T) {
	h := hashPassword("some password")
	if !checkPassword(h, "some password") || checkPassword(h, "Some password") || checkPassword("junk", "junk") {
		t.Error("password check is wrong")
	}
}
