package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/viitorveloso/ledgergo/internal/domain"
	"github.com/viitorveloso/ledgergo/internal/money"
	"github.com/viitorveloso/ledgergo/internal/pix"
	"github.com/viitorveloso/ledgergo/internal/platform/postgres"
)

// These tests exercise the real database guarantees (row locking, unique
// constraints, atomic commit/rollback). They run only when
// LEDGERGO_TEST_DATABASE_URL points at a disposable Postgres instance.
//
//	LEDGERGO_TEST_DATABASE_URL="postgres://postgres:postgres@127.0.0.1:5432/ledgergo_test?sslmode=disable" \
//	  go test -race ./internal/platform/postgres/...

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("LEDGERGO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LEDGERGO_TEST_DATABASE_URL to run Postgres integration tests")
	}
	db, err := postgres.Open(context.Background(), dsn, 30)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := postgres.Migrate(context.Background(), db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// Clean slate for every test.
	if _, err := db.Exec(`TRUNCATE transactions, accounts RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newAccount(t *testing.T, repo *postgres.Repository, number string, balanceCents int64) domain.AccountID {
	t.Helper()
	id := domain.AccountID(uuid.NewString())
	acc := &domain.Account{
		ID:      id,
		Number:  number,
		Holder:  "Holder " + number,
		Balance: money.FromCents(balanceCents),
	}
	if err := repo.CreateAccount(context.Background(), acc); err != nil {
		t.Fatalf("create account: %v", err)
	}
	return id
}

func balanceOf(t *testing.T, repo *postgres.Repository, id domain.AccountID) int64 {
	t.Helper()
	acc, err := repo.GetAccount(context.Background(), id)
	if err != nil || acc == nil {
		t.Fatalf("get account: %v", err)
	}
	return acc.Balance.Cents()
}

func TestIntegration_BasicTransfer(t *testing.T) {
	db := testDB(t)
	repo := postgres.NewRepository(db)
	svc := pix.New(pix.Config{Repo: repo})

	src := newAccount(t, repo, "0001", 100_00)
	dst := newAccount(t, repo, "0002", 0)

	res, err := svc.ProcessPix(context.Background(), pix.Command{
		IdempotencyKey: uuid.NewString(),
		Source:         src,
		Dest:           dst,
		AmountCents:    30_00,
		Description:    "transferência",
	})
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	if res.Replayed {
		t.Error("first call should not replay")
	}
	if got := balanceOf(t, repo, src); got != 70_00 {
		t.Errorf("source balance = %d, want 7000", got)
	}
	if got := balanceOf(t, repo, dst); got != 30_00 {
		t.Errorf("dest balance = %d, want 3000", got)
	}

	// The transaction is retrievable by its idempotency key.
	found, err := repo.FindTransactionByKey(context.Background(), res.Transaction.IdempotencyKey)
	if err != nil || found == nil {
		t.Fatalf("find by key: %v", err)
	}
	if found.EndToEndID == "" {
		t.Error("expected a PIX end-to-end id")
	}
}

// TestIntegration_ConcurrentOverdraft is the headline test: many concurrent
// withdrawals against a balance that cannot cover them all. SELECT ... FOR
// UPDATE must serialise them so the balance never goes negative.
func TestIntegration_ConcurrentOverdraft(t *testing.T) {
	db := testDB(t)
	repo := postgres.NewRepository(db)
	svc := pix.New(pix.Config{Repo: repo})

	src := newAccount(t, repo, "0001", 10_00) // R$ 10,00
	dst := newAccount(t, repo, "0002", 0)

	const n = 50
	const amount = 1_00 // at most 10 can succeed

	var wg sync.WaitGroup
	var ok, insufficient, other int64
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := svc.ProcessPix(context.Background(), pix.Command{
				IdempotencyKey: uuid.NewString(),
				Source:         src,
				Dest:           dst,
				AmountCents:    amount,
			})
			switch {
			case err == nil:
				atomic.AddInt64(&ok, 1)
			case isInsufficient(err):
				atomic.AddInt64(&insufficient, 1)
			default:
				atomic.AddInt64(&other, 1)
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()

	if ok != 10 {
		t.Errorf("successful = %d, want 10", ok)
	}
	if insufficient != n-10 {
		t.Errorf("insufficient = %d, want %d", insufficient, n-10)
	}
	if got := balanceOf(t, repo, src); got != 0 {
		t.Errorf("final source balance = %d, want 0 (never negative)", got)
	}
	if got := balanceOf(t, repo, dst); got != 10_00 {
		t.Errorf("final dest balance = %d, want 1000", got)
	}
}

// TestIntegration_ConcurrentIdempotency fires the same idempotency key from many
// goroutines. The unique constraint must guarantee exactly one debit.
func TestIntegration_ConcurrentIdempotency(t *testing.T) {
	db := testDB(t)
	repo := postgres.NewRepository(db)
	svc := pix.New(pix.Config{Repo: repo})

	src := newAccount(t, repo, "0001", 100_00)
	dst := newAccount(t, repo, "0002", 0)

	const n = 30
	key := uuid.NewString()
	cmd := pix.Command{IdempotencyKey: key, Source: src, Dest: dst, AmountCents: 5_00}

	var wg sync.WaitGroup
	var replays int64
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := svc.ProcessPix(context.Background(), cmd)
			if err != nil {
				t.Errorf("goroutine %d: %v", i, err)
				return
			}
			if res.Replayed {
				atomic.AddInt64(&replays, 1)
			}
			ids[i] = res.Transaction.ID
		}(i)
	}
	wg.Wait()

	if replays != n-1 {
		t.Errorf("replays = %d, want %d", replays, n-1)
	}
	if got := balanceOf(t, repo, src); got != 95_00 {
		t.Errorf("source balance = %d, want 9500 (debited exactly once)", got)
	}
	for i := 1; i < n; i++ {
		if ids[i] != ids[0] {
			t.Fatalf("goroutine %d observed a different transaction id", i)
		}
	}

	// Exactly one row exists for the key.
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM transactions WHERE idempotency_key = $1`, key).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Errorf("transaction rows for key = %d, want 1", count)
	}
}

// TestIntegration_CrossingTransfersNoDeadlock runs A->B and B->A concurrently
// many times. The deterministic lock ordering must prevent deadlocks, and no
// money may be created or destroyed.
func TestIntegration_CrossingTransfersNoDeadlock(t *testing.T) {
	db := testDB(t)
	repo := postgres.NewRepository(db)
	svc := pix.New(pix.Config{Repo: repo})

	a := newAccount(t, repo, "0001", 100_00)
	b := newAccount(t, repo, "0002", 100_00)
	const total = 200_00

	const pairs = 40
	var wg sync.WaitGroup
	for i := 0; i < pairs; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err := svc.ProcessPix(context.Background(), pix.Command{
				IdempotencyKey: uuid.NewString(), Source: a, Dest: b, AmountCents: 1_00,
			})
			if err != nil && !isInsufficient(err) {
				t.Errorf("A->B: %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			_, err := svc.ProcessPix(context.Background(), pix.Command{
				IdempotencyKey: uuid.NewString(), Source: b, Dest: a, AmountCents: 1_00,
			})
			if err != nil && !isInsufficient(err) {
				t.Errorf("B->A: %v", err)
			}
		}()
	}
	wg.Wait()

	// Conservation of money: the two balances must still sum to the original.
	sum := balanceOf(t, repo, a) + balanceOf(t, repo, b)
	if sum != total {
		t.Errorf("balance sum = %d, want %d (money must be conserved)", sum, total)
	}
}

func isInsufficient(err error) bool {
	return errors.Is(err, domain.ErrInsufficientFunds)
}

