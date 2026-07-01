// Package httpapi is the HTTP delivery layer: routing, middleware, and handlers
// that translate between JSON and the pix use case. It maps domain errors to
// status codes and never contains business rules of its own.
package httpapi

import (
	"encoding/json"
	"net/http"
)

// pixRequest is the POST /api/pix body. Amount is explicit centavos: the client
// sends 1000 for R$ 10,00, so no float ever touches the wire.
type pixRequest struct {
	SourceAccountID string `json:"source_account_id"`
	DestAccountID   string `json:"dest_account_id"`
	AmountCents     int64  `json:"amount_cents"`
	Description     string `json:"description"`
}

// pixResponse is returned for a processed (or replayed) PIX.
type pixResponse struct {
	TransactionID   string `json:"transaction_id"`
	EndToEndID      string `json:"end_to_end_id"`
	Status          string `json:"status"`
	SourceAccountID string `json:"source_account_id"`
	DestAccountID   string `json:"dest_account_id"`
	AmountCents     int64  `json:"amount_cents"`
	AmountFormatted string `json:"amount_formatted"`
	Replayed        bool   `json:"replayed"`
	CreatedAt       string `json:"created_at"`
}

// createAccountRequest is the POST /api/accounts body.
type createAccountRequest struct {
	Number              string `json:"number"`
	Holder              string `json:"holder"`
	InitialBalanceCents int64  `json:"initial_balance_cents"`
}

// accountResponse describes an account.
type accountResponse struct {
	ID               string `json:"id"`
	Number           string `json:"number"`
	Holder           string `json:"holder"`
	BalanceCents     int64  `json:"balance_cents"`
	BalanceFormatted string `json:"balance_formatted"`
	CreatedAt        string `json:"created_at"`
}

// errorResponse is the uniform error envelope.
type errorResponse struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, errorResponse{Error: msg, Code: code})
}
