package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"

	"github.com/lib/pq"
	"github.com/viitorveloso/ledgergo/internal/domain"
	"github.com/viitorveloso/ledgergo/internal/money"
	"github.com/viitorveloso/ledgergo/internal/pix"
)

// Repository is the Postgres-backed implementation of pix.Repository plus the
// account read/write helpers the HTTP layer needs.
type Repository struct {
	db *sql.DB
}

// NewRepository wraps a *sql.DB.
func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

// Compile-time assertion that Repository satisfies the use-case port.
var _ pix.Repository = (*Repository)(nil)

const txColumns = `id, idempotency_key, request_hash, end_to_end_id,
	source_account_id, dest_account_id, amount_cents, type, status, description, created_at`

// FindTransactionByKey looks up a transaction by its idempotency key outside any
// transaction. Returns (nil, nil) when absent.
func (r *Repository) FindTransactionByKey(ctx context.Context, key string) (*domain.Transaction, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+txColumns+` FROM transactions WHERE idempotency_key = $1`, key)
	t, err := scanTransaction(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find transaction by key: %w", err)
	}
	return t, nil
}

// Transact runs fn inside a READ COMMITTED transaction, committing on success
// and rolling back on any error. READ COMMITTED is sufficient here because every
// balance read is taken under an explicit row lock (SELECT ... FOR UPDATE),
// which is what actually serialises concurrent debits.
func (r *Repository) Transact(ctx context.Context, fn func(tx pix.Tx) error) error {
	sqlTx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	if err := fn(&pgTx{tx: sqlTx}); err != nil {
		_ = sqlTx.Rollback()
		return err
	}
	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// pgTx is the transactional handle passed to the use case.
type pgTx struct {
	tx *sql.Tx
}

// LockAccounts issues SELECT ... FOR UPDATE for the requested accounts.
//
// Deadlock avoidance: the IDs are sorted and the query also carries ORDER BY id,
// so every transaction acquires locks in the same global order. Two crossing
// transfers (A->B and B->A) therefore lock A before B in both, and one simply
// waits for the other instead of deadlocking.
func (q *pgTx) LockAccounts(ctx context.Context, ids ...domain.AccountID) (map[domain.AccountID]*domain.Account, error) {
	sorted := make([]string, len(ids))
	for i, id := range ids {
		sorted[i] = string(id)
	}
	sort.Strings(sorted)

	rows, err := q.tx.QueryContext(ctx,
		`SELECT id, number, holder, balance, created_at, updated_at
		 FROM accounts
		 WHERE id = ANY($1::uuid[])
		 ORDER BY id
		 FOR UPDATE`, pq.Array(sorted))
	if err != nil {
		return nil, fmt.Errorf("lock accounts: %w", err)
	}
	defer rows.Close()

	out := make(map[domain.AccountID]*domain.Account, len(ids))
	for rows.Next() {
		var (
			a       domain.Account
			id      string
			balance int64
		)
		if err := rows.Scan(&id, &a.Number, &a.Holder, &balance, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan account: %w", err)
		}
		a.ID = domain.AccountID(id)
		a.Balance = money.FromCents(balance)
		out[a.ID] = &a
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate accounts: %w", err)
	}
	return out, nil
}

// SaveAccount persists the balance of a locked account.
func (q *pgTx) SaveAccount(ctx context.Context, a *domain.Account) error {
	_, err := q.tx.ExecContext(ctx,
		`UPDATE accounts SET balance = $2, updated_at = now() WHERE id = $1`,
		string(a.ID), a.Balance.Cents())
	if err != nil {
		return fmt.Errorf("save account: %w", err)
	}
	return nil
}

// InsertTransaction appends the ledger row. A unique-constraint violation on the
// idempotency key is translated to domain.ErrDuplicateKey so the use case can
// replay the original transaction.
func (q *pgTx) InsertTransaction(ctx context.Context, t *domain.Transaction) error {
	var dest any
	if t.Dest != nil {
		dest = string(*t.Dest)
	}
	_, err := q.tx.ExecContext(ctx,
		`INSERT INTO transactions (`+txColumns+`)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		t.ID, t.IdempotencyKey, t.RequestHash, t.EndToEndID,
		string(t.Source), dest, t.Amount.Cents(), string(t.Type),
		string(t.Status), t.Description, t.CreatedAt)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			return domain.ErrDuplicateKey
		}
		return fmt.Errorf("insert transaction: %w", err)
	}
	return nil
}

// --- Account helpers used by the HTTP layer (outside the money-moving tx) ---

// CreateAccount inserts a new account and populates the DB-generated timestamps.
func (r *Repository) CreateAccount(ctx context.Context, a *domain.Account) error {
	err := r.db.QueryRowContext(ctx,
		`INSERT INTO accounts (id, number, holder, balance)
		 VALUES ($1, $2, $3, $4)
		 RETURNING created_at, updated_at`,
		string(a.ID), a.Number, a.Holder, a.Balance.Cents(),
	).Scan(&a.CreatedAt, &a.UpdatedAt)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			return fmt.Errorf("account number already exists: %w", err)
		}
		return fmt.Errorf("create account: %w", err)
	}
	return nil
}

// GetAccount returns an account by ID, or (nil, nil) if it does not exist.
func (r *Repository) GetAccount(ctx context.Context, id domain.AccountID) (*domain.Account, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT id, number, holder, balance, created_at, updated_at FROM accounts WHERE id = $1`,
		string(id))
	var (
		a       domain.Account
		rawID   string
		balance int64
	)
	err := row.Scan(&rawID, &a.Number, &a.Holder, &balance, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get account: %w", err)
	}
	a.ID = domain.AccountID(rawID)
	a.Balance = money.FromCents(balance)
	return &a, nil
}

// scanTransaction reads one transaction row.
func scanTransaction(row *sql.Row) (*domain.Transaction, error) {
	var (
		t      domain.Transaction
		source string
		dest   sql.NullString
		amount int64
		typ    string
		status string
	)
	err := row.Scan(&t.ID, &t.IdempotencyKey, &t.RequestHash, &t.EndToEndID,
		&source, &dest, &amount, &typ, &status, &t.Description, &t.CreatedAt)
	if err != nil {
		return nil, err
	}
	t.Source = domain.AccountID(source)
	if dest.Valid {
		d := domain.AccountID(dest.String)
		t.Dest = &d
	}
	t.Amount = money.FromCents(amount)
	t.Type = domain.TxType(typ)
	t.Status = domain.TxStatus(status)
	return &t, nil
}

