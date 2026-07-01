package pix

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/viitorveloso/ledgergo/internal/domain"
)

const (
	acctA = domain.AccountID("aaaaaaaa-0000-0000-0000-000000000001")
	acctB = domain.AccountID("bbbbbbbb-0000-0000-0000-000000000002")
)

func newService(store *fakeStore) *Service {
	return New(Config{Repo: store})
}

func TestProcessPix_HappyPath(t *testing.T) {
	store := newFakeStore()
	store.seed(acctA, 10_00) // R$ 10,00
	store.seed(acctB, 0)
	svc := newService(store)

	res, err := svc.ProcessPix(context.Background(), Command{
		IdempotencyKey: "key-1",
		Source:         acctA,
		Dest:           acctB,
		AmountCents:    3_00,
		Description:    "almoço",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Replayed {
		t.Error("first call must not be a replay")
	}
	if res.Transaction.Status != domain.TxCompleted {
		t.Errorf("status = %s, want COMPLETED", res.Transaction.Status)
	}
	if got := store.balance(acctA).Cents(); got != 7_00 {
		t.Errorf("source balance = %d, want 700", got)
	}
	if got := store.balance(acctB).Cents(); got != 3_00 {
		t.Errorf("dest balance = %d, want 300", got)
	}
	if store.inserts != 1 {
		t.Errorf("inserts = %d, want 1", store.inserts)
	}
}

func TestProcessPix_InsufficientFunds(t *testing.T) {
	store := newFakeStore()
	store.seed(acctA, 1_00)
	store.seed(acctB, 0)
	svc := newService(store)

	_, err := svc.ProcessPix(context.Background(), Command{
		IdempotencyKey: "key-1", Source: acctA, Dest: acctB, AmountCents: 5_00,
	})
	if !errors.Is(err, domain.ErrInsufficientFunds) {
		t.Fatalf("err = %v, want ErrInsufficientFunds", err)
	}
	// Nothing moved and the key was NOT consumed by the failed attempt.
	if store.balance(acctA).Cents() != 1_00 || store.balance(acctB).Cents() != 0 {
		t.Error("balances must be unchanged after an insufficient-funds failure")
	}
	if store.inserts != 0 {
		t.Errorf("inserts = %d, want 0", store.inserts)
	}
}

func TestProcessPix_Validation(t *testing.T) {
	store := newFakeStore()
	store.seed(acctA, 10_00)
	store.seed(acctB, 0)
	svc := newService(store)
	ctx := context.Background()

	tests := []struct {
		name string
		cmd  Command
		want error
	}{
		{"missing key", Command{Source: acctA, Dest: acctB, AmountCents: 100}, ErrMissingIdempotencyKey},
		{"zero amount", Command{IdempotencyKey: "k", Source: acctA, Dest: acctB, AmountCents: 0}, domain.ErrInvalidAmount},
		{"negative amount", Command{IdempotencyKey: "k", Source: acctA, Dest: acctB, AmountCents: -1}, domain.ErrInvalidAmount},
		{"same account", Command{IdempotencyKey: "k", Source: acctA, Dest: acctA, AmountCents: 100}, domain.ErrSameAccount},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := svc.ProcessPix(ctx, tt.cmd); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestProcessPix_AccountNotFound(t *testing.T) {
	store := newFakeStore()
	store.seed(acctA, 10_00)
	svc := newService(store)

	_, err := svc.ProcessPix(context.Background(), Command{
		IdempotencyKey: "k", Source: acctA, Dest: acctB, AmountCents: 100,
	})
	if !errors.Is(err, domain.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrAccountNotFound", err)
	}
}

func TestProcessPix_IdempotentReplay(t *testing.T) {
	store := newFakeStore()
	store.seed(acctA, 10_00)
	store.seed(acctB, 0)
	svc := newService(store)
	ctx := context.Background()

	cmd := Command{IdempotencyKey: "same-key", Source: acctA, Dest: acctB, AmountCents: 4_00}

	first, err := svc.ProcessPix(ctx, cmd)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, err := svc.ProcessPix(ctx, cmd)
	if err != nil {
		t.Fatalf("second: %v", err)
	}

	if second.Replayed != true {
		t.Error("second identical call must be a replay")
	}
	if first.Transaction.ID != second.Transaction.ID {
		t.Error("replay must return the original transaction")
	}
	// The money moved exactly once.
	if store.balance(acctA).Cents() != 6_00 {
		t.Errorf("source balance = %d, want 600 (debited once)", store.balance(acctA).Cents())
	}
	if store.inserts != 1 {
		t.Errorf("inserts = %d, want 1", store.inserts)
	}
}

func TestProcessPix_IdempotencyConflict(t *testing.T) {
	store := newFakeStore()
	store.seed(acctA, 10_00)
	store.seed(acctB, 0)
	svc := newService(store)
	ctx := context.Background()

	base := Command{IdempotencyKey: "k", Source: acctA, Dest: acctB, AmountCents: 1_00}
	if _, err := svc.ProcessPix(ctx, base); err != nil {
		t.Fatalf("first: %v", err)
	}
	// Same key, different amount -> conflict, not a replay.
	conflict := base
	conflict.AmountCents = 2_00
	if _, err := svc.ProcessPix(ctx, conflict); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("err = %v, want ErrIdempotencyConflict", err)
	}
}

// TestProcessPix_ConcurrentSameKey fires the identical request from many
// goroutines at once. Exactly one transfer must occur; the rest replay.
func TestProcessPix_ConcurrentSameKey(t *testing.T) {
	store := newFakeStore()
	store.seed(acctA, 100_00)
	store.seed(acctB, 0)
	svc := newService(store)

	const n = 50
	cmd := Command{IdempotencyKey: "dup-key", Source: acctA, Dest: acctB, AmountCents: 5_00}

	var wg sync.WaitGroup
	var replays int64
	txIDs := make([]string, n)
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
			txIDs[i] = res.Transaction.ID
		}(i)
	}
	wg.Wait()

	if store.inserts != 1 {
		t.Errorf("inserts = %d, want exactly 1", store.inserts)
	}
	if replays != n-1 {
		t.Errorf("replays = %d, want %d", replays, n-1)
	}
	if got := store.balance(acctA).Cents(); got != 95_00 {
		t.Errorf("source debited %d times worth; balance = %d, want 9500", (100_00-got)/5_00, got)
	}
	// Every goroutine observed the same winning transaction.
	for i := 1; i < n; i++ {
		if txIDs[i] != txIDs[0] {
			t.Fatalf("goroutine %d saw a different transaction id", i)
		}
	}
}

// TestProcessPix_ConcurrentOverdraft has more concurrent withdrawals than the
// balance can cover, each with a distinct key. The balance must never go
// negative: exactly floor(balance/amount) succeed.
func TestProcessPix_ConcurrentOverdraft(t *testing.T) {
	store := newFakeStore()
	store.seed(acctA, 10_00) // R$ 10,00
	store.seed(acctB, 0)
	svc := newService(store)

	const n = 50
	const amount = 1_00 // R$ 1,00 each -> at most 10 can succeed

	var wg sync.WaitGroup
	var ok, insufficient int64
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := svc.ProcessPix(context.Background(), Command{
				IdempotencyKey: "wd-" + string(rune('a'+i%26)) + string(rune('0'+i/26)),
				Source:         acctA,
				Dest:           acctB,
				AmountCents:    amount,
			})
			switch {
			case err == nil:
				atomic.AddInt64(&ok, 1)
			case errors.Is(err, domain.ErrInsufficientFunds):
				atomic.AddInt64(&insufficient, 1)
			default:
				t.Errorf("goroutine %d: unexpected error %v", i, err)
			}
		}(i)
	}
	wg.Wait()

	if ok != 10 {
		t.Errorf("successful withdrawals = %d, want 10", ok)
	}
	if insufficient != n-10 {
		t.Errorf("insufficient = %d, want %d", insufficient, n-10)
	}
	if got := store.balance(acctA).Cents(); got != 0 {
		t.Errorf("final source balance = %d, want 0 (never negative)", got)
	}
	if got := store.balance(acctB).Cents(); got != 10_00 {
		t.Errorf("final dest balance = %d, want 1000", got)
	}
}

