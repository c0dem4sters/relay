package delivery

import (
	"testing"
	"time"
)

func TestBackoffCeilingGrowsAndCaps(t *testing.T) {
	b := Backoff{Base: 10 * time.Millisecond, Factor: 2, Cap: 100 * time.Millisecond}

	want := []time.Duration{
		10 * time.Millisecond,  // attempt 1: base
		20 * time.Millisecond,  // attempt 2: base*2
		40 * time.Millisecond,  // attempt 3
		80 * time.Millisecond,  // attempt 4
		100 * time.Millisecond, // attempt 5: capped (would be 160ms)
		100 * time.Millisecond, // attempt 6: still capped
	}
	for i, w := range want {
		attempt := i + 1
		if got := b.ceiling(attempt); got != w {
			t.Errorf("ceiling(%d) = %s, want %s", attempt, got, w)
		}
	}
}

func TestBackoffCeilingMonotonic(t *testing.T) {
	b := Backoff{Base: 5 * time.Millisecond, Factor: 1.7, Cap: time.Second}
	prev := time.Duration(-1)
	for attempt := 1; attempt <= 20; attempt++ {
		got := b.ceiling(attempt)
		if got < prev {
			t.Fatalf("ceiling not monotonic: ceiling(%d)=%s < previous %s", attempt, got, prev)
		}
		if got > b.Cap {
			t.Fatalf("ceiling(%d)=%s exceeded cap %s", attempt, got, b.Cap)
		}
		prev = got
	}
}

func TestBackoffDelayWithinBounds(t *testing.T) {
	b := Backoff{Base: 8 * time.Millisecond, Factor: 2, Cap: 200 * time.Millisecond}
	for attempt := 1; attempt <= 12; attempt++ {
		ceil := b.ceiling(attempt)
		for i := 0; i < 500; i++ {
			d := b.Delay(attempt)
			if d < 0 {
				t.Fatalf("Delay(%d) = %s, want >= 0", attempt, d)
			}
			if d > ceil {
				t.Fatalf("Delay(%d) = %s, want <= ceiling %s (full jitter upper bound)", attempt, d, ceil)
			}
		}
	}
}

func TestBackoffDelayAttemptFloor(t *testing.T) {
	b := Backoff{Base: 10 * time.Millisecond, Factor: 2, Cap: time.Second}
	// attempt < 1 is clamped to attempt 1's ceiling, never panics or goes negative.
	if got := b.ceiling(0); got != b.Base {
		t.Errorf("ceiling(0) = %s, want base %s", got, b.Base)
	}
	if got := b.ceiling(-5); got != b.Base {
		t.Errorf("ceiling(-5) = %s, want base %s", got, b.Base)
	}
}

func TestBackoffNoOverflow(t *testing.T) {
	// A huge attempt with an aggressive factor must clamp to cap, not overflow to a
	// negative or absurd duration.
	b := Backoff{Base: time.Second, Factor: 10, Cap: 5 * time.Minute}
	for _, attempt := range []int{50, 100, 1000} {
		if got := b.ceiling(attempt); got != b.Cap {
			t.Errorf("ceiling(%d) = %s, want cap %s", attempt, got, b.Cap)
		}
		if d := b.Delay(attempt); d < 0 || d > b.Cap {
			t.Errorf("Delay(%d) = %s, want within [0, %s]", attempt, d, b.Cap)
		}
	}
}

func TestBackoffCaplessLargeAttemptNoPanic(t *testing.T) {
	// A capless backoff (Cap<=0) with a large attempt drives the ceiling to
	// MaxInt64; Delay must clamp so int64(ceil)+1 cannot overflow to a negative
	// argument and panic rand.Int64N. (Config forbids Cap<=0, but the value type
	// must be safe when constructed directly.)
	b := Backoff{Base: time.Hour, Factor: 10, Cap: 0}
	for _, attempt := range []int{1, 50, 1000} {
		d := b.Delay(attempt) // must not panic
		if d < 0 {
			t.Errorf("Delay(%d) = %s, want >= 0", attempt, d)
		}
	}
}
