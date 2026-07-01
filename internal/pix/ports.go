package pix

import (
	"context"
	"time"

	"github.com/viitorveloso/ledgergo/internal/domain"
	"github.com/viitorveloso/ledgergo/internal/money"
)

// Repository is the persistence boundary the use case depends on. The concrete
// implementation lives in internal/platform/postgres, but the use case only
// ever sees these interfaces, so it can be unit-tested with an in-memory fake.
type Repository interface {
	// FindTransactionByKey is the idempotency fast path: it runs outside the
	// money-moving transaction to cheaply short-circuit duplicate requests.
	// Returns (nil, nil) when the key has never been seen.
	FindTransactionByKey(ctx context.Context, key string) (*domain.Transaction, error)

	// Transact runs fn inside a single database transaction. Everything fn does
	// through the Tx handle commits atomically, or rolls back entirely if fn
	// returns a non-nil error.
	Transact(ctx context.Context, fn func(tx Tx) error) error
}

// Tx is the set of operations available inside a database transaction. It is the
// only place row-level locking is expressed.
type Tx interface {
	// LockAccounts issues SELECT ... FOR UPDATE for the given accounts, always
	// in a deterministic order to avoid deadlocks between crossing transfers.
	// Only existing accounts appear in the returned map.
	LockAccounts(ctx context.Context, ids ...domain.AccountID) (map[domain.AccountID]*domain.Account, error)

	// SaveAccount persists an updated balance for a locked account.
	SaveAccount(ctx context.Context, a *domain.Account) error

	// InsertTransaction appends the ledger record. It returns
	// domain.ErrDuplicateKey when the idempotency key already exists, which is
	// how a concurrent duplicate is detected inside the transaction.
	InsertTransaction(ctx context.Context, t *domain.Transaction) error
}

// Notifier receives fire-and-forget events after a transaction commits. It must
// never block or fail the request path: the money has already moved.
type Notifier interface {
	CreditReceived(ctx context.Context, e CreditEvent)
}

// CreditEvent is emitted once a PIX credit is durably committed. StreamPulse
// turns it into a real-time WebSocket push to the recipient.
type CreditEvent struct {
	TransactionID string
	AccountID     domain.AccountID
	Amount        money.Money
	EndToEndID    string
	OccurredAt    time.Time
}

