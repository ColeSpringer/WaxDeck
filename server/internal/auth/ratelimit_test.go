package auth

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The policy these tests pin is a product decision rather than an
// implementation detail: it is what a household actually feels when
// several people sign in or ask to join at once. It had no test, which is
// how the shape of the ladder came to be something you had to read the
// code to learn - and the `now` seam exists for exactly this.

func newAt(t time.Time) (*RateLimiter, *time.Time) {
	clock := t
	l := &RateLimiter{m: map[string]*failureState{}, now: func() time.Time { return clock }}
	return l, &clock
}

// spend makes n attempts, each of which must be let through.
func spend(t *testing.T, l *RateLimiter, n int, keys ...string) {
	t.Helper()
	for i := range n {
		if !l.Take(keys...) {
			t.Fatalf("attempt %d of %d was refused", i+1, n)
		}
	}
}

// The first freeAttempts cost nothing, and after them the wait doubles
// from baseBackoff. Walked the way a handler walks it: one refused is not
// charged.
func TestBackoffLadder(t *testing.T) {
	l, clock := newAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	const key = "join-ip:198.51.100.7"

	want := []time.Duration{
		0, 0, 0, 0, 0, // freeAttempts, immediate
		30 * time.Second,
		time.Minute,
		2 * time.Minute,
		4 * time.Minute,
		8 * time.Minute,
		// By here the elapsed total has passed failureWindow, so the
		// counter restarts and the next attempts are free again. The
		// ladder never reaches maxBackoff on a steady drip; only a
		// caller hammering inside one window gets there.
		0,
		0,
	}
	for i, expect := range want {
		waited := time.Duration(0)
		for !l.Take(key) {
			*clock = clock.Add(time.Second)
			waited += time.Second
			if waited > 30*time.Minute {
				t.Fatalf("attempt %d was never allowed", i+1)
			}
		}
		if waited != expect {
			t.Errorf("attempt %d waited %v, want %v", i+1, waited, expect)
		}
	}
}

// Idling out the window returns a key to free, which is what stops a
// burst from costing anything an hour later.
func TestWindowReset(t *testing.T) {
	l, clock := newAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	const key = "login-ip:198.51.100.7"

	spend(t, l, freeAttempts, key)
	if l.Take(key) {
		t.Fatal("the key should be locked after freeAttempts failures")
	}
	*clock = clock.Add(failureWindow + time.Minute)
	// All of them again: the counter restarts, it does not resume.
	spend(t, l, freeAttempts, key)
}

// One success releases the key. This is the login path's own valve, and
// it is why a mistyped password strands nobody: the next correct one
// clears the address for everyone sharing it. Asking to join has no
// equivalent - it burns on every outcome by design - so its budget comes
// back only with the window.
func TestSuccessClears(t *testing.T) {
	l, clock := newAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	const key = "login-ip:198.51.100.7"

	spend(t, l, freeAttempts, key)
	if l.Take(key) {
		t.Fatal("the key should be locked after freeAttempts failures")
	}
	l.Success(key)
	// Released at once, and it stays released.
	spend(t, l, 1, key)
	*clock = clock.Add(time.Second)
	spend(t, l, 1, key)
}

// An attempt is charged as it is made, not as it fails, or as many as can
// be sent together would all be let through. One that says nothing about
// whoever made it is given back.
func TestAttemptsTogetherAreCountedToo(t *testing.T) {
	l, _ := newAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	const ip, name = "login-ip:198.51.100.7", "login-acct:alice"

	var let atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if l.Take(ip, name) {
				let.Add(1)
			}
		})
	}
	wg.Wait()
	if let.Load() != freeAttempts {
		t.Fatalf("%d of fifty at once were let through, want %d", let.Load(), freeAttempts)
	}
	l.GiveBack(ip, name)
	spend(t, l, 1, ip, name)
	// Locked by one of its keys, an attempt is charged to none of them.
	l.Success(ip)
	if l.Take(ip, name) {
		t.Fatal("the name should still be locked")
	}
	spend(t, l, freeAttempts, ip)
}

// Somebody whose name was guessed at is not locked out by their own right
// password: a lock goes with the attempt that set it, past the first too.
func TestAnAttemptGivenBackLeavesNoLock(t *testing.T) {
	l, clock := newAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	const name = "login-acct:sam"

	spend(t, l, freeAttempts, name)
	*clock = clock.Add(baseBackoff)
	for range 3 {
		spend(t, l, 1, name)
		l.GiveBack(name)
	}
	// The guesses still count: the next that stands is the sixth.
	spend(t, l, 1, name)
	*clock = clock.Add(2*baseBackoff - time.Second)
	if l.Take(name) {
		t.Fatal("the sixth attempt should lock for twice as long as the fifth")
	}
}

// Keys are independent: one guessed account never locks another, and one
// noisy address never locks a second one.
func TestKeysAreIndependent(t *testing.T) {
	l, _ := newAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	spend(t, l, freeAttempts, "login-acct:alice")
	if l.Take("login-acct:alice") {
		t.Fatal("alice should be locked")
	}
	if !l.Take("login-acct:bob") {
		t.Fatal("bob should be untouched by alice's failures")
	}
	if !l.Take("login-ip:198.51.100.7") {
		t.Fatal("the address key should be untouched by an account key")
	}
}
