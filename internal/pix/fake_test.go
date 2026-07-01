package pix

import (
	"context"
	"sync"

	"github.com/viitorveloso/ledgergo/internal/domain"
	"github.com/viitorveloso/ledgergo/internal/money"
)

// fakeStore is a minimal in-memory stand-in for the Postgres repository. It
// emulates the two guarantees the real database gives the use case:
//
//   - Atomicity: buffered writes are applied to the store only when the
//     transaction function returns nil; a returned error discards them.
//   - Serialisation of locked rows: Transact holds a single mutex for the whole
//     function, which is exactly how contended FOR UPDATE rows behave — one
//     transaction at a time.
//
// That lets the concurrency tests assert real invariants (no overdraft, no
// double debit) without a running database.
type fakeStore struct {
	mu       sync.Mutex
	accounts map[domain.AccountID]*domain.Account
	byKey    map[string]*domain.Transaction
	inserts  int // count of successful InsertTransaction commits
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		accounts: map[domain.AccountID]*domain.Account{},
		byKey:    map[string]*domain.Transaction{},
	}
}

func (s *fakeStore) seed(id domain.AccountID, balanceCents int64) {
	s.accounts[id] = &domain.Account{
		ID:      id,
		Number:  string(id),
		Holder:  "Test " + string(id),
		Balance: money.FromCents(balanceCents),
	}
}

func (s *fakeStore) balance(id domain.AccountID) money.Money {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accounts[id].Balance
}

// FindTransactionByKey runs outside a transaction (fast path).
func (s *fakeStore) FindTransactionByKey(_ context.Context, key string) (*domain.Transaction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.byKey[key]; ok {
		return cloneTx(t), nil
	}
	return nil, nil
}

func (s *fakeStore) Transact(_ context.Context, fn func(tx Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock() // serialise: the whole unit runs with the store locked

	tx := &fakeTx{store: s, writes: map[domain.AccountID]*domain.Account{}}
	if err := fn(tx); err != nil {
		return err // rollback: buffered writes and inserts are dropped
	}
	// commit
	for id, a := range tx.writes {
		s.accounts[id] = a
	}
	if tx.inserted != nil {
		s.byKey[tx.inserted.IdempotencyKey] = tx.inserted
		s.inserts++
	}
	return nil
}

type fakeTx struct {
	store    *fakeStore
	writes   map[domain.AccountID]*domain.Account
	inserted *domain.Transaction
}

func (t *fakeTx) LockAccounts(_ context.Context, ids ...domain.AccountID) (map[domain.AccountID]*domain.Account, error) {
	out := map[domain.AccountID]*domain.Account{}
	for _, id := range ids {
		if a, ok := t.store.accounts[id]; ok {
			cp := *a // clone so mutations stay in the transaction until commit
			out[id] = &cp
		}
	}
	return out, nil
}

func (t *fakeTx) SaveAccount(_ context.Context, a *domain.Account) error {
	t.writes[a.ID] = a
	return nil
}

func (t *fakeTx) InsertTransaction(_ context.Context, tr *domain.Transaction) error {
	if _, exists := t.store.byKey[tr.IdempotencyKey]; exists {
		return domain.ErrDuplicateKey
	}
	t.inserted = tr
	return nil
}

func cloneTx(t *domain.Transaction) *domain.Transaction {
	cp := *t
	if t.Dest != nil {
		d := *t.Dest
		cp.Dest = &d
	}
	return &cp
}

