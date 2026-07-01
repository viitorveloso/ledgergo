package money

import (
	"errors"
	"math"
	"testing"
)

func TestString(t *testing.T) {
	cases := map[Money]string{
		0:         "R$ 0,00",
		1:         "R$ 0,01",
		99:        "R$ 0,99",
		100:       "R$ 1,00",
		1000:      "R$ 10,00",
		123456:    "R$ 1.234,56",
		100000000: "R$ 1.000.000,00",
		-500:      "-R$ 5,00",
	}
	for in, want := range cases {
		if got := in.String(); got != want {
			t.Errorf("Money(%d).String() = %q, want %q", int64(in), got, want)
		}
	}
}

func TestAddSub(t *testing.T) {
	a, b := FromCents(1000), FromCents(250)
	if sum, err := a.Add(b); err != nil || sum != 1250 {
		t.Errorf("Add = %d, %v; want 1250, nil", sum, err)
	}
	if diff, err := a.Sub(b); err != nil || diff != 750 {
		t.Errorf("Sub = %d, %v; want 750, nil", diff, err)
	}
}

func TestOverflow(t *testing.T) {
	if _, err := FromCents(math.MaxInt64).Add(1); !errors.Is(err, ErrOverflow) {
		t.Errorf("expected overflow on MaxInt64+1, got %v", err)
	}
	if _, err := FromCents(math.MinInt64).Sub(1); !errors.Is(err, ErrOverflow) {
		t.Errorf("expected overflow on MinInt64-1, got %v", err)
	}
}

func TestParseBRL(t *testing.T) {
	ok := map[string]Money{
		"10":       1000,
		"10,50":    1050,
		"10.50":    1050,
		"1.234,56": 123456,
		"R$ 5,00":  500,
		"0,01":     1,
		"1000":     100000,
		"-5,00":    -500,
	}
	for in, want := range ok {
		got, err := ParseBRL(in)
		if err != nil || got != want {
			t.Errorf("ParseBRL(%q) = %d, %v; want %d, nil", in, got, err, want)
		}
	}

	bad := []string{"", "abc", "10,500", "1,2,3", "R$"}
	for _, in := range bad {
		if _, err := ParseBRL(in); err == nil {
			t.Errorf("ParseBRL(%q) expected error, got nil", in)
		}
	}
}
