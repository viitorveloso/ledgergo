package notifier

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/viitorveloso/ledgergo/internal/pix"
)

// HTTPTransport POSTs credit events to a StreamPulse webhook as JSON. It exists
// so the whole pipeline is runnable end to end without a gRPC toolchain; the
// gRPC transport is a drop-in replacement documented in proto/streampulse.proto.
type HTTPTransport struct {
	url    string
	client *http.Client
}

// NewHTTP builds an HTTPTransport targeting url.
func NewHTTP(url string) *HTTPTransport {
	return &HTTPTransport{
		url:    url,
		client: &http.Client{Timeout: 10 * time.Second},
	}
}

// httpEvent is the wire representation. amount_cents stays an integer end to end.
type httpEvent struct {
	Type          string `json:"type"`
	TransactionID string `json:"transaction_id"`
	AccountID     string `json:"account_id"`
	AmountCents   int64  `json:"amount_cents"`
	EndToEndID    string `json:"end_to_end_id"`
	OccurredAt    string `json:"occurred_at"`
}

// Send delivers the event, returning an error on any non-2xx response.
func (t *HTTPTransport) Send(ctx context.Context, e pix.CreditEvent) error {
	payload := httpEvent{
		Type:          "CREDIT_RECEIVED",
		TransactionID: e.TransactionID,
		AccountID:     e.AccountID.String(),
		AmountCents:   e.Amount.Cents(),
		EndToEndID:    e.EndToEndID,
		OccurredAt:    e.OccurredAt.UTC().Format(time.RFC3339),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal event: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := t.client.Do(req)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("streampulse returned %d", resp.StatusCode)
	}
	return nil
}

// Name identifies the transport in logs.
func (t *HTTPTransport) Name() string { return "http" }

