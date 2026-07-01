package httpapi

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/viitorveloso/ledgergo/internal/config"
)

// NewServer wires routes and middleware into a configured *http.Server. Routes
// use the Go 1.22 ServeMux method+pattern syntax, so no third-party router is
// needed.
func NewServer(cfg config.Config, h *Handler, log *slog.Logger) *http.Server {
	mux := http.NewServeMux()

	// Unauthenticated probes.
	mux.HandleFunc("/healthz", h.Health)
	mux.HandleFunc("/readyz", h.Ready)

	// Authenticated business routes.
	protected := auth(cfg.JWTSecret)
	mux.Handle("/api/pix", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only POST is allowed")
			return
		}
		h.CreatePix(w, r)
	})))
	mux.Handle("/api/accounts", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only POST is allowed")
			return
		}
		h.CreateAccount(w, r)
	})))
	mux.Handle("/api/accounts/", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only GET is allowed")
			return
		}
		h.GetAccount(w, r)
	})))

	// Global middleware, outermost first.
	handler := chain(mux,
		requestID,
		logging(log),
		recoverer(log),
	)

	return &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

