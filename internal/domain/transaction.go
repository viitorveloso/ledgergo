package domain

import (
	"fmt"
	"time"

	"github.com/viitorveloso/ledgergo/internal/money"
)

// TxType classifies a ledger movement.
type TxType string

const (
	// TxPixTransfer is an internal PIX between two accounts on this ledger.
	TxPixTransfer TxType = "PIX_TRANSFER"
	// TxPixOut is an outbound PIX settled against the Central Bank (no internal
	// destination account). Reserved for the external-settlement flow.
	TxPixOut TxType = "PIX_OUT"
)

// TxStatus is the lifecycle state of a transaction.
type TxStatus string

const (
	TxCompleted TxStatus = "COMPLETED"
	TxFailed    TxStatus = "FAILED"
)

// Transaction is an immutable, append-only ledger record. Once written it is
// never updated; corrections happen as new compensating transactions.
//
// The row doubles as the idempotency ledger: IdempotencyKey carries a UNIQUE
// constraint, so persisting the transaction and claiming the key are the same
// atomic act. You cannot move the money without recording the key, nor record
// the key without moving the money.
type Transaction struct {
	ID             string
	IdempotencyKey string
	// RequestHash fingerprints the semantic request. A retry with the same key
	// but a different fingerprint is a conflict, not a replay.
	RequestHash string
	// EndToEndID is the PIX end-to-end identifier (Bacen's Exxxxxxxx format).
	EndToEndID string

	Source AccountID
	// Dest is nil for outbound PIX settled externally.
	Dest *AccountID

	Amount      money.Money
	Type        TxType
	Status      TxStatus
	Description string
	CreatedAt   time.Time
}

// NewEndToEndID builds a PIX end-to-end identifier: 'E' + 8-digit ISPB +
// yyyyMMddHHmm + 11-char suffix, totalling 32 characters, per the Bacen spec.
func NewEndToEndID(ispb string, at time.Time, suffix string) string {
	return fmt.Sprintf("E%s%s%s", ispb, at.Format("200601021504"), suffix)
}

