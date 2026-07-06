// Package postgres contains the pgx/sqlc adapters that implement the domain
// repository ports over a Postgres database. It is the only place that knows
// about SQL, pgx, and the generated sqlcgen types; everything it exposes to the
// rest of relay is expressed in domain terms.
package postgres

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/c0dem4sters/relay/internal/domain"
)

// wrapErr wraps err with a message and translates pgx's "no rows" sentinel into
// domain.ErrNotFound. Wrapping with %w keeps errors.Is(err, domain.ErrNotFound)
// working for callers while attaching operation context for logs.
func wrapErr(op string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%s: %w", op, domain.ErrNotFound)
	}
	return fmt.Errorf("%s: %w", op, err)
}
