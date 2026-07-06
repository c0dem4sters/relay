// Package postgres contains the pgx/sqlc adapters that implement the domain
// repository ports over a Postgres database. It is the only place that knows
// about SQL, pgx, and the generated sqlcgen types; everything it exposes to the
// rest of relay is expressed in domain terms.
package postgres

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/c0dem4sters/relay/internal/domain"
)

// uniqueViolationCode is the Postgres SQLSTATE for a unique_violation.
const uniqueViolationCode = "23505"

// wrapErr wraps err with a message and translates pgx's "no rows" sentinel into
// domain.ErrNotFound. Wrapping with %w keeps errors.Is(err, domain.ErrNotFound)
// working for callers while attaching operation context for logs.
func wrapErr(op string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%s: %w", op, domain.ErrNotFound)
	}
	return fmt.Errorf("%s: %w", op, err)
}

// isUniqueViolation reports whether err is (or wraps) a Postgres unique_violation
// (SQLSTATE 23505). Used to translate a duplicate-insert into domain.ErrDuplicate.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == uniqueViolationCode
}
