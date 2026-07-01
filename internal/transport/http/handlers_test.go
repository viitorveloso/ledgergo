package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/viitorveloso/ledgergo/internal/config"
	"github.com/viitorveloso/ledgergo/internal/domain"
	"github.com/viitorveloso/ledgergo/internal/money"
	"github.com/viitorveloso/ledgergo/internal/pix"
)

func slogDiscard() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

const testSecret = "test-secret"

// stubProcessor lets each test dictate the use-case outcome.
type stubProcessor struct {
	result *pix.Result
	err    error
	gotCmd pix.Command
}

func (s *stubProcessor) ProcessPix(_ context.Context, cmd pix.Command) (*pix.Result, error) {
	s.gotCmd = cmd
	return s.result, s.err
}

type stubAccounts struct{}

func (stubAccounts) CreateAccount(context.Context, *domain.Account) error { return nil }
func (stubAccounts) GetAccount(context.Context, domain.AccountID) (*domain.Account, error) {
	return nil, nil
}

func testServer(p PixProcessor) http.Handler {
	h := NewHandler(p, stubAccounts{}, nil, slogDiscard())
	return NewServer(config.Config{HTTPAddr: ":0", JWTSecret: testSecret}, h, slogDiscard()).Handler
}

func validToken(t *testing.T) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Subject:   "user-123",
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	})
	s, err := tok.SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return s
}

func pixBody() string {
	return `{"source_account_id":"a","dest_account_id":"b","amount_cents":1000,"description":"x"}`
}

func completedResult() *pix.Result {
	dest := domain.AccountID("b")
	return &pix.Result{Transaction: &domain.Transaction{
		ID:         "tx-1",
		EndToEndID: "E000000002020",
		Source:     "a",
		Dest:       &dest,
		Amount:     money.FromCents(1000),
		Status:     domain.TxCompleted,
		CreatedAt:  time.Now(),
	}}
}

func TestCreatePix_Success(t *testing.T) {
	srv := testServer(&stubProcessor{result: completedResult()})

	req := httptest.NewRequest(http.MethodPost, "/api/pix", strings.NewReader(pixBody()))
	req.Header.Set("Authorization", "Bearer "+validToken(t))
	req.Header.Set("X-Idempotency-Key", "idem-1")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
	var resp pixResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.TransactionID != "tx-1" || resp.Replayed {
		t.Errorf("unexpected response: %+v", resp)
	}
	if resp.AmountFormatted != "R$ 10,00" {
		t.Errorf("amount_formatted = %q, want R$ 10,00", resp.AmountFormatted)
	}
}

func TestCreatePix_MissingIdempotencyKey(t *testing.T) {
	srv := testServer(&stubProcessor{result: completedResult()})

	req := httptest.NewRequest(http.MethodPost, "/api/pix", strings.NewReader(pixBody()))
	req.Header.Set("Authorization", "Bearer "+validToken(t))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestCreatePix_Replay(t *testing.T) {
	res := completedResult()
	res.Replayed = true
	srv := testServer(&stubProcessor{result: res})

	req := httptest.NewRequest(http.MethodPost, "/api/pix", strings.NewReader(pixBody()))
	req.Header.Set("Authorization", "Bearer "+validToken(t))
	req.Header.Set("X-Idempotency-Key", "idem-1")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 on replay", rec.Code)
	}
	if rec.Header().Get("Idempotent-Replayed") != "true" {
		t.Error("missing Idempotent-Replayed header")
	}
}

func TestCreatePix_ErrorMapping(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"insufficient funds", domain.ErrInsufficientFunds, http.StatusPaymentRequired},
		{"account not found", domain.ErrAccountNotFound, http.StatusNotFound},
		{"same account", domain.ErrSameAccount, http.StatusUnprocessableEntity},
		{"invalid amount", domain.ErrInvalidAmount, http.StatusUnprocessableEntity},
		{"idempotency conflict", domain.ErrIdempotencyConflict, http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := testServer(&stubProcessor{err: tc.err})
			req := httptest.NewRequest(http.MethodPost, "/api/pix", strings.NewReader(pixBody()))
			req.Header.Set("Authorization", "Bearer "+validToken(t))
			req.Header.Set("X-Idempotency-Key", "idem-1")
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestCreatePix_AuthRequired(t *testing.T) {
	srv := testServer(&stubProcessor{result: completedResult()})

	// No Authorization header.
	req := httptest.NewRequest(http.MethodPost, "/api/pix", strings.NewReader(pixBody()))
	req.Header.Set("X-Idempotency-Key", "idem-1")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", rec.Code)
	}

	// Bad token.
	req = httptest.NewRequest(http.MethodPost, "/api/pix", strings.NewReader(pixBody()))
	req.Header.Set("Authorization", "Bearer not-a-jwt")
	req.Header.Set("X-Idempotency-Key", "idem-1")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad token: status = %d, want 401", rec.Code)
	}
}

func TestHealth(t *testing.T) {
	srv := testServer(&stubProcessor{})
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

