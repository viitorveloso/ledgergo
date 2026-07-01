package domain

import "errors"

// Domain-level sentinel errors. The transport layer maps each of these to an
// HTTP status; the use case never speaks HTTP directly.
var (
	// ErrAccountNotFound is returned when a source or destination account does
	// not exist.
	ErrAccountNotFound = errors.New("account not found")

	// ErrInsufficientFunds is returned when the source balance cannot cover the
	// requested amount. This is the invariant the row-level lock protects.
	ErrInsufficientFunds = errors.New("insufficient funds")

	// ErrInvalidAmount is returned for non-positive transfer amounts.
	ErrInvalidAmount = errors.New("amount must be positive")

	// ErrSameAccount is returned when source and destination are identical.
	ErrSameAccount = errors.New("source and destination accounts must differ")

	// ErrDuplicateKey signals that an idempotency key was already persisted.
	// The repository returns it on a unique-constraint violation so the use
	// case can fall back to replaying the original transaction.
	ErrDuplicateKey = errors.New("idempotency key already used")

	// ErrIdempotencyConflict is returned when a known idempotency key is reused
	// with a different request payload. Retrying a request must be byte-for-byte
	// identical; anything else is a client bug we refuse to guess about.
	ErrIdempotencyConflict = errors.New("idempotency key reused with a different payload")
)
