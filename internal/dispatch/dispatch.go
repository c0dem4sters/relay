// Package dispatch is the worker's claim stage: it pulls due deliveries out of
// Postgres, atomically leasing them so no two workers take the same one. It is
// kept separate from internal/delivery (the HTTP send + retry stage) so the
// v0.2 broker split is seamless -- there, cmd/dispatcher will reuse this package
// to publish claimed work to RabbitMQ while the worker consumes from the queue.
// In v0.1 the single worker binary calls Claim then hands each delivery to the
// delivery stage.
//
// It depends only on the domain DeliveryClaimer port, never on the store
// concretes, so it is testable with a fake and swappable without rewrites.
package dispatch

import (
	"context"
	"time"

	"github.com/c0dem4sters/relay/internal/domain"
)

// Claimer claims a batch of due deliveries per call, applying a fixed batch size
// and crash-recovery lease. It is safe for concurrent use (it holds only the
// claim port plus immutable config).
type Claimer struct {
	deliveries domain.DeliveryClaimer
	batchSize  int
	lease      time.Duration
}

// NewClaimer wires a Claimer over the given claim port. batchSize is floored at
// 1 and lease at a small positive value defensively, so a mis-wired zero can
// never turn Claim into a no-op or a zero-length lease.
func NewClaimer(deliveries domain.DeliveryClaimer, batchSize int, lease time.Duration) *Claimer {
	if batchSize < 1 {
		batchSize = 1
	}
	if lease <= 0 {
		lease = time.Second
	}
	return &Claimer{deliveries: deliveries, batchSize: batchSize, lease: lease}
}

// Claim atomically claims up to batchSize due deliveries, leasing each for the
// configured duration, and returns them (never nil on success; empty when
// nothing is due).
func (c *Claimer) Claim(ctx context.Context) ([]domain.Delivery, error) {
	return c.deliveries.ClaimDue(ctx, c.batchSize, c.lease)
}
