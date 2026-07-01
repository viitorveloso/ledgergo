package domain

import (
	"time"

	"github.com/viitorveloso/ledgergo/internal/money"
)

// AccountID is the UUID of an account, kept as a distinct type so it cannot be
// accidentally swapped with a transaction ID or a raw string.
type AccountID string

func (id AccountID) String() string { return string(id) }

// Account is a balance holder. Balance is always non-negative; the invariant is
// enforced here in memory, again by the database CHECK constraint, and a third
// time by the SELECT ... FOR UPDATE lock that serialises concurrent debits.
type Account struct {
	ID        AccountID
	Number    string
	Holder    string
	Balance   money.Money
	CreatedAt time.Time
	UpdatedAt time.Time
}

// CanDebit reports whether the account can afford amount.
func (a *Account) CanDebit(amount money.Money) bool {
	return a.Balance.GreaterOrEqual(amount)
}

// Debit subtracts amount from the balance, returning ErrInsufficientFunds if the
// balance would go negative. This is the single place the overdraft rule lives.
func (a *Account) Debit(amount money.Money) error {
	if !amount.IsPositive() {
		return ErrInvalidAmount
	}
	if !a.CanDebit(amount) {
		return ErrInsufficientFunds
	}
	newBalance, err := a.Balance.Sub(amount)
	if err != nil {
		return err
	}
	a.Balance = newBalance
	return nil
}

// Credit adds amount to the balance.
func (a *Account) Credit(amount money.Money) error {
	if !amount.IsPositive() {
		return ErrInvalidAmount
	}
	newBalance, err := a.Balance.Add(amount)
	if err != nil {
		return err
	}
	a.Balance = newBalance
	return nil
}

