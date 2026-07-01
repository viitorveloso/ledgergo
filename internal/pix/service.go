package pix

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/viitorveloso/ledgergo/internal/domain"
	"github.com/viitorveloso/ledgergo/internal/money"
)

// ErrMissingIdempotencyKey is returned when a request arrives without a key.
// Without one there is no safe way to deduplicate retries, so we refuse.
var ErrMissingIdempotencyKey = errors.New("idempotency key is required")

// errReplayRace is an internal sentinel: a concurrent duplicate was detected
// inside the transaction. It is never returned to callers; the service catches
// it and replays the original transaction instead.
var errReplayRace = errors.New("pix: concurrent duplicate, replay original")

// Command is the input to ProcessPix. Amount is expressed in centavos so the
// value crosses the boundary as an exact int64, never a float.
type Command struct {
	IdempotencyKey string
	Source         domain.AccountID
	Dest           domain.AccountID
	AmountCents    int64
	Description    string
}

// Result reports the outcome. Replayed is true when the request matched a
// previously processed idempotency key and no new money moved.
type Result struct {
	Transaction *domain.Transaction
	Replayed    bool
}

// Service orchestrates the PIX flow. It holds no mutable state and is safe for
// concurrent use.
type Service struct {
	repo     Repository
	notifier Notifier
	ispb     string
	now      func() time.Time
	newID    func() string
	log      *slog.Logger
}

// Config wires a Service. Only Repo is mandatory; the rest have sane defaults.
type Config struct {
	Repo     Repository
	Notifier Notifier
	ISPB     string // 8-digit bank identifier used in PIX end-to-end IDs
	Now      func() time.Time
	NewID    func() string
	Logger   *slog.Logger
}

// New builds a Service from cfg, applying defaults.
func New(cfg Config) *Service {
	s := &Service{
		repo:     cfg.Repo,
		notifier: cfg.Notifier,
		ispb:     cfg.ISPB,
		now:      cfg.Now,
		newID:    cfg.NewID,
		log:      cfg.Logger,
	}
	if s.ispb == "" {
		s.ispb = "00000000"
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.newID == nil {
		s.newID = func() string { return uuid.NewString() }
	}
	if s.notifier == nil {
		s.notifier = noopNotifier{}
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	return s
}

// ProcessPix runs the full flow: validate, idempotency check, locked ACID
// transfer, and post-commit notification.
//
// Ordering inside the transaction is deliberate:
//  1. Lock both accounts (FOR UPDATE) in a deterministic order.
//  2. Insert the ledger row, which claims the idempotency key. A duplicate is
//     detected here, before any balance changes, so a replay never fails on
//     stale funds.
//  3. Debit the source and credit the destination.
//  4. Persist both balances.
//
// A failure at any step rolls back the whole unit, so the key is only ever
// consumed by a transfer that actually completed.
func (s *Service) ProcessPix(ctx context.Context, cmd Command) (*Result, error) {
	if err := s.validate(cmd); err != nil {
		return nil, err
	}

	amount := money.FromCents(cmd.AmountCents)
	reqHash := requestHash(cmd)

	// Fast path: most duplicates are a double-tapped "send" button and never
	// touch a lock.
	if existing, err := s.repo.FindTransactionByKey(ctx, cmd.IdempotencyKey); err != nil {
		return nil, fmt.Errorf("idempotency lookup: %w", err)
	} else if existing != nil {
		if existing.RequestHash != reqHash {
			return nil, domain.ErrIdempotencyConflict
		}
		return &Result{Transaction: existing, Replayed: true}, nil
	}

	var committed *domain.Transaction
	err := s.repo.Transact(ctx, func(tx Tx) error {
		accounts, err := tx.LockAccounts(ctx, cmd.Source, cmd.Dest)
		if err != nil {
			return fmt.Errorf("lock accounts: %w", err)
		}
		src, ok := accounts[cmd.Source]
		if !ok {
			return domain.ErrAccountNotFound
		}
		dst, ok := accounts[cmd.Dest]
		if !ok {
			return domain.ErrAccountNotFound
		}

		t := s.buildTransaction(cmd, amount, reqHash)

		// Claim the idempotency key. If a concurrent request already committed
		// this key, the unique constraint fires and we replay instead.
		if err := tx.InsertTransaction(ctx, t); err != nil {
			if errors.Is(err, domain.ErrDuplicateKey) {
				return errReplayRace
			}
			return fmt.Errorf("insert transaction: %w", err)
		}

		if err := src.Debit(amount); err != nil {
			return err // ErrInsufficientFunds rolls back the claim above
		}
		if err := dst.Credit(amount); err != nil {
			return err
		}
		if err := tx.SaveAccount(ctx, src); err != nil {
			return fmt.Errorf("save source: %w", err)
		}
		if err := tx.SaveAccount(ctx, dst); err != nil {
			return fmt.Errorf("save destination: %w", err)
		}

		committed = t
		return nil
	})

	if errors.Is(err, errReplayRace) {
		// The winning transaction committed on another goroutine; return it.
		original, ferr := s.repo.FindTransactionByKey(ctx, cmd.IdempotencyKey)
		if ferr != nil {
			return nil, fmt.Errorf("replay lookup: %w", ferr)
		}
		if original == nil {
			return nil, fmt.Errorf("replay lookup: key vanished after conflict")
		}
		return &Result{Transaction: original, Replayed: true}, nil
	}
	if err != nil {
		return nil, err
	}

	// The transfer is durable. Notify the recipient out of band; a failure here
	// must not undo or delay the completed transaction.
	s.notifier.CreditReceived(ctx, CreditEvent{
		TransactionID: committed.ID,
		AccountID:     cmd.Dest,
		Amount:        amount,
		EndToEndID:    committed.EndToEndID,
		OccurredAt:    committed.CreatedAt,
	})

	return &Result{Transaction: committed, Replayed: false}, nil
}

func (s *Service) validate(cmd Command) error {
	if cmd.IdempotencyKey == "" {
		return ErrMissingIdempotencyKey
	}
	if cmd.AmountCents <= 0 {
		return domain.ErrInvalidAmount
	}
	if cmd.Source == "" || cmd.Dest == "" {
		return domain.ErrAccountNotFound
	}
	if cmd.Source == cmd.Dest {
		return domain.ErrSameAccount
	}
	return nil
}

func (s *Service) buildTransaction(cmd Command, amount money.Money, reqHash string) *domain.Transaction {
	at := s.now().UTC()
	dest := cmd.Dest
	return &domain.Transaction{
		ID:             s.newID(),
		IdempotencyKey: cmd.IdempotencyKey,
		RequestHash:    reqHash,
		EndToEndID:     domain.NewEndToEndID(s.ispb, at, e2eSuffix(s.newID())),
		Source:         cmd.Source,
		Dest:           &dest,
		Amount:         amount,
		Type:           domain.TxPixTransfer,
		Status:         domain.TxCompleted,
		Description:    cmd.Description,
		CreatedAt:      at,
	}
}

// requestHash fingerprints the money-affecting fields of a request. Two requests
// with the same idempotency key must carry the same fingerprint or we treat it
// as a client error rather than silently replaying a different transfer.
func requestHash(cmd Command) string {
	payload := cmd.Source.String() + "|" + cmd.Dest.String() + "|" +
		strconv.FormatInt(cmd.AmountCents, 10) + "|" + cmd.Description
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// e2eSuffix derives an 11-char alphanumeric suffix for the PIX end-to-end ID
// from a UUID (dashes stripped).
func e2eSuffix(id string) string {
	clean := ""
	for _, r := range id {
		if r != '-' {
			clean += string(r)
		}
		if len(clean) == 11 {
			break
		}
	}
	return clean
}

// noopNotifier is the default when no notifier is configured.
type noopNotifier struct{}

func (noopNotifier) CreditReceived(context.Context, CreditEvent) {}

