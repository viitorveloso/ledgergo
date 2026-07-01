// Package money implements a currency type backed by int64 to avoid the
// rounding errors inherent to float64. Amounts are stored as the smallest
// currency unit (centavos): R$ 10,00 is represented as Money(1000).
//
// Never use float for money. 0.1 + 0.2 != 0.3 in IEEE-754, and in a ledger
// that discrepancy is a lawsuit, not a rounding hint.
package money

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Money is an amount in centavos (1/100 of a Real).
type Money int64

// Sentinel errors returned by the arithmetic helpers.
var (
	ErrOverflow      = errors.New("money: arithmetic overflow")
	ErrNegative      = errors.New("money: amount cannot be negative")
	ErrInvalidFormat = errors.New("money: invalid amount format")
)

// FromCents builds a Money value from a raw centavos count.
func FromCents(c int64) Money { return Money(c) }

// Cents returns the underlying centavos count.
func (m Money) Cents() int64 { return int64(m) }

// IsZero reports whether the amount is exactly zero.
func (m Money) IsZero() bool { return m == 0 }

// IsPositive reports whether the amount is strictly greater than zero.
func (m Money) IsPositive() bool { return m > 0 }

// GreaterOrEqual reports whether m >= other.
func (m Money) GreaterOrEqual(other Money) bool { return m >= other }

// Add returns m+other, guarding against int64 overflow.
func (m Money) Add(other Money) (Money, error) {
	a, b := int64(m), int64(other)
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, ErrOverflow
	}
	return Money(a + b), nil
}

// Sub returns m-other, guarding against int64 overflow.
func (m Money) Sub(other Money) (Money, error) {
	a, b := int64(m), int64(other)
	if (b < 0 && a > math.MaxInt64+b) || (b > 0 && a < math.MinInt64+b) {
		return 0, ErrOverflow
	}
	return Money(a - b), nil
}

// String renders the amount in Brazilian format, e.g. "R$ 1.234,56".
func (m Money) String() string {
	neg := m < 0
	cents := int64(m)
	if neg {
		cents = -cents
	}
	reais := cents / 100
	frac := cents % 100

	// Group the integer part with dots as thousands separators.
	digits := strconv.FormatInt(reais, 10)
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	b.WriteString("R$ ")
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(d)
	}
	fmt.Fprintf(&b, ",%02d", frac)
	return b.String()
}

// ParseBRL parses a human amount such as "10", "10,50" or "1.234,56" (and the
// dot-decimal variant "10.50") into Money. It is intended for CLI/test input,
// not for the API, which takes explicit centavos.
func ParseBRL(s string) (Money, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "R$")
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, ErrInvalidFormat
	}

	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")

	// Normalise separators to a single dot decimal point.
	switch {
	case strings.Contains(s, ",") && strings.Contains(s, "."):
		// Brazilian: dots are thousands separators, comma is the decimal.
		s = strings.ReplaceAll(s, ".", "")
		s = strings.ReplaceAll(s, ",", ".")
	case strings.Contains(s, ","):
		s = strings.ReplaceAll(s, ",", ".")
	}

	intPart, fracPart, hasFrac := strings.Cut(s, ".")
	if intPart == "" {
		intPart = "0"
	}
	reais, err := strconv.ParseInt(intPart, 10, 64)
	if err != nil {
		return 0, ErrInvalidFormat
	}

	var frac int64
	if hasFrac {
		if len(fracPart) > 2 {
			return 0, ErrInvalidFormat // sub-centavo precision is not allowed
		}
		fracPart = (fracPart + "00")[:2]
		frac, err = strconv.ParseInt(fracPart, 10, 64)
		if err != nil {
			return 0, ErrInvalidFormat
		}
	}

	cents := reais*100 + frac
	if neg {
		cents = -cents
	}
	return Money(cents), nil
}
