package delivery

import (
	"math"
	"math/rand/v2"
	"time"
)

// Backoff computes the wait before a retry using capped exponential backoff with
// full jitter. It is an immutable value and safe for concurrent use: the jitter
// draws from math/rand/v2's top-level generator, which is goroutine-safe.
type Backoff struct {
	// Base is the ceiling for the first retry's wait.
	Base time.Duration
	// Factor is the exponential growth per attempt (>= 1).
	Factor float64
	// Cap is the maximum ceiling the exponential growth is clamped to.
	Cap time.Duration
}

// Delay returns the wait before retry number attempt (1-based). It is "full
// jitter": a uniformly random duration in [0, ceiling(attempt)], where the
// ceiling is Base*Factor^(attempt-1) clamped to Cap. Full jitter can return 0
// (an immediate retry), which spreads a thundering herd best; the reschedule
// still moves next_attempt_at forward from its prior due time because the DB
// clock has advanced.
func (b Backoff) Delay(attempt int) time.Duration {
	ceil := b.ceiling(attempt)
	if ceil <= 0 {
		return 0
	}
	// Int64N needs a positive argument; make the upper bound inclusive with +1, but
	// clamp so a capless (Cap<=0) large attempt whose ceiling is MaxInt64 cannot
	// overflow int64(ceil)+1 into a negative argument and panic.
	n := int64(ceil)
	if n < math.MaxInt64 {
		n++
	}
	return time.Duration(rand.Int64N(n))
}

// ceiling returns Base*Factor^(attempt-1), clamped to Cap and guarded against
// float overflow (a huge attempt yields Cap, never a negative or infinite value).
func (b Backoff) ceiling(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if b.Base <= 0 {
		return 0
	}
	exp := float64(b.Base) * math.Pow(b.Factor, float64(attempt-1))
	capf := float64(b.Cap)
	if b.Cap > 0 && exp > capf {
		return b.Cap
	}
	if math.IsInf(exp, 1) || exp > float64(math.MaxInt64) {
		if b.Cap > 0 {
			return b.Cap
		}
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(exp)
}
