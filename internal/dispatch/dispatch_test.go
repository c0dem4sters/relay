package dispatch_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/c0dem4sters/relay/internal/dispatch"
	"github.com/c0dem4sters/relay/internal/domain"
)

// fakeClaimer records the arguments the Claimer passes down and returns a canned
// result, so we can pin the batch-size/lease pass-through without a database.
type fakeClaimer struct {
	gotLimit int
	gotLease time.Duration
	ret      []domain.Delivery
	err      error
}

func (f *fakeClaimer) ClaimDue(_ context.Context, limit int, lease time.Duration) ([]domain.Delivery, error) {
	f.gotLimit = limit
	f.gotLease = lease
	return f.ret, f.err
}

func TestClaimerPassesBatchSizeAndLease(t *testing.T) {
	want := []domain.Delivery{{}, {}}
	f := &fakeClaimer{ret: want}
	c := dispatch.NewClaimer(f, 7, 30*time.Second)

	got, err := c.Claim(context.Background())
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("Claim returned %d deliveries, want %d", len(got), len(want))
	}
	if f.gotLimit != 7 {
		t.Errorf("claim limit = %d, want 7", f.gotLimit)
	}
	if f.gotLease != 30*time.Second {
		t.Errorf("claim lease = %s, want 30s", f.gotLease)
	}
}

func TestClaimerFloorsInvalidConfig(t *testing.T) {
	f := &fakeClaimer{}
	// A mis-wired zero batch/lease must never turn Claim into a no-op or a
	// zero-length lease.
	c := dispatch.NewClaimer(f, 0, 0)
	if _, err := c.Claim(context.Background()); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if f.gotLimit < 1 {
		t.Errorf("claim limit = %d, want floored to >= 1", f.gotLimit)
	}
	if f.gotLease <= 0 {
		t.Errorf("claim lease = %s, want floored to > 0", f.gotLease)
	}
}

func TestClaimerPropagatesError(t *testing.T) {
	sentinel := errors.New("boom")
	c := dispatch.NewClaimer(&fakeClaimer{err: sentinel}, 1, time.Second)
	if _, err := c.Claim(context.Background()); !errors.Is(err, sentinel) {
		t.Fatalf("Claim error = %v, want to wrap sentinel", err)
	}
}
