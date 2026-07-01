package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/viitorveloso/ledgergo/internal/domain"
	"github.com/viitorveloso/ledgergo/internal/money"
	"github.com/viitorveloso/ledgergo/internal/pix"
)

// PixProcessor is the use-case dependency the handlers need. Depending on the
// interface (not the concrete *pix.Service) keeps the handlers unit-testable.
type PixProcessor interface {
	ProcessPix(ctx context.Context, cmd pix.Command) (*pix.Result, error)
}

// Accounts is the account read/write dependency (satisfied by the Postgres repo).
type Accounts interface {
	CreateAccount(ctx context.Context, a *domain.Account) error
	GetAccount(ctx context.Context, id domain.AccountID) (*domain.Account, error)
}

// Pinger reports database readiness for the health check.
type Pinger interface {
	PingContext(ctx context.Context) error
}

// Handler holds the dependencies for all routes.
type Handler struct {
	pix      PixProcessor
	accounts Accounts
	pinger   Pinger
	newID    func() string
	log      *slog.Logger
}

// NewHandler builds a Handler.
func NewHandler(processor PixProcessor, accounts Accounts, pinger Pinger, log *slog.Logger) *Handler {
	return &Handler{
		pix:      processor,
		accounts: accounts,
		pinger:   pinger,
		newID:    uuid.NewString,
		log:      log,
	}
}

// CreatePix handles POST /api/pix.
func (h *Handler) CreatePix(w http.ResponseWriter, r *http.Request) {
	// The idempotency key comes from the client (a UUID minted per attempt) and
	// is mandatory: without it a retried request could debit twice.
	key := r.Header.Get("X-Idempotency-Key")
	if key == "" {
		writeError(w, http.StatusBadRequest, "missing_idempotency_key", "X-Idempotency-Key header is required")
		return
	}

	var req pixRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_body", err.Error())
		return
	}

	res, err := h.pix.ProcessPix(r.Context(), pix.Command{
		IdempotencyKey: key,
		Source:         domain.AccountID(req.SourceAccountID),
		Dest:           domain.AccountID(req.DestAccountID),
		AmountCents:    req.AmountCents,
		Description:    req.Description,
	})
	if err != nil {
		status, code := mapError(err)
		if status == http.StatusInternalServerError {
			h.log.Error("pix processing failed", "error", err, "idempotency_key", key)
		}
		writeError(w, status, code, err.Error())
		return
	}

	t := res.Transaction
	dest := ""
	if t.Dest != nil {
		dest = t.Dest.String()
	}
	resp := pixResponse{
		TransactionID:   t.ID,
		EndToEndID:      t.EndToEndID,
		Status:          string(t.Status),
		SourceAccountID: t.Source.String(),
		DestAccountID:   dest,
		AmountCents:     t.Amount.Cents(),
		AmountFormatted: t.Amount.String(),
		Replayed:        res.Replayed,
		CreatedAt:       t.CreatedAt.UTC().Format(time.RFC3339),
	}

	// A replay returns the original result with 200; a fresh transfer is 201.
	status := http.StatusCreated
	if res.Replayed {
		status = http.StatusOK
		w.Header().Set("Idempotent-Replayed", "true")
	}
	writeJSON(w, status, resp)
}

// CreateAccount handles POST /api/accounts (onboarding / dev convenience).
func (h *Handler) CreateAccount(w http.ResponseWriter, r *http.Request) {
	var req createAccountRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_body", err.Error())
		return
	}
	if req.Number == "" || req.Holder == "" {
		writeError(w, http.StatusUnprocessableEntity, "invalid_account", "number and holder are required")
		return
	}
	if req.InitialBalanceCents < 0 {
		writeError(w, http.StatusUnprocessableEntity, "invalid_amount", "initial balance cannot be negative")
		return
	}

	acc := &domain.Account{
		ID:      domain.AccountID(h.newID()),
		Number:  req.Number,
		Holder:  req.Holder,
		Balance: money.FromCents(req.InitialBalanceCents),
	}
	if err := h.accounts.CreateAccount(r.Context(), acc); err != nil {
		h.log.Error("create account failed", "error", err)
		writeError(w, http.StatusConflict, "account_conflict", "could not create account (number may already exist)")
		return
	}
	writeJSON(w, http.StatusCreated, toAccountResponse(acc))
}

// GetAccount handles GET /api/accounts/{id}.
func (h *Handler) GetAccount(w http.ResponseWriter, r *http.Request) {
	id := domain.AccountID(r.PathValue("id"))
	acc, err := h.accounts.GetAccount(r.Context(), id)
	if err != nil {
		h.log.Error("get account failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "could not load account")
		return
	}
	if acc == nil {
		writeError(w, http.StatusNotFound, "account_not_found", "account not found")
		return
	}
	writeJSON(w, http.StatusOK, toAccountResponse(acc))
}

// Health is a liveness probe.
func (h *Handler) Health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// Ready is a readiness probe that verifies the database connection.
func (h *Handler) Ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if h.pinger != nil {
		if err := h.pinger.PingContext(ctx); err != nil {
			writeError(w, http.StatusServiceUnavailable, "not_ready", "database unavailable")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func toAccountResponse(a *domain.Account) accountResponse {
	return accountResponse{
		ID:               a.ID.String(),
		Number:           a.Number,
		Holder:           a.Holder,
		BalanceCents:     a.Balance.Cents(),
		BalanceFormatted: a.Balance.String(),
		CreatedAt:        a.CreatedAt.UTC().Format(time.RFC3339),
	}
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

// mapError translates a domain error into an HTTP status and machine code.
func mapError(err error) (int, string) {
	switch {
	case errors.Is(err, pix.ErrMissingIdempotencyKey):
		return http.StatusBadRequest, "missing_idempotency_key"
	case errors.Is(err, domain.ErrInvalidAmount):
		return http.StatusUnprocessableEntity, "invalid_amount"
	case errors.Is(err, domain.ErrSameAccount):
		return http.StatusUnprocessableEntity, "same_account"
	case errors.Is(err, domain.ErrAccountNotFound):
		return http.StatusNotFound, "account_not_found"
	case errors.Is(err, domain.ErrInsufficientFunds):
		return http.StatusPaymentRequired, "insufficient_funds"
	case errors.Is(err, domain.ErrIdempotencyConflict):
		return http.StatusConflict, "idempotency_conflict"
	default:
		return http.StatusInternalServerError, "internal_error"
	}
}

// interface assertion: *sql.DB satisfies Pinger.
var _ Pinger = (*sql.DB)(nil)

