// Package notifier delivers post-commit events to downstream services such as
// StreamPulse. Delivery is asynchronous and best-effort: the money has already
// moved when an event is emitted, so a slow or failing notifier must never
// block or fail the request that produced it.
package notifier

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/viitorveloso/ledgergo/internal/pix"
)

// Transport performs the actual delivery of an event. Swapping log for HTTP or
// gRPC is a matter of providing a different Transport; the use case never
// knows which one is wired in.
type Transport interface {
	Send(ctx context.Context, e pix.CreditEvent) error
	Name() string
}

// Dispatcher implements pix.Notifier. It hands events to a bounded pool of
// worker goroutines through a buffered channel. This is the piece that lets one
// process fan out thousands of notifications without spawning an unbounded
// number of goroutines: back-pressure is handled by the buffer, and a full
// buffer drops the event with a warning rather than stalling a PIX.
type Dispatcher struct {
	transport Transport
	log       *slog.Logger
	events    chan pix.CreditEvent
	wg        sync.WaitGroup
	timeout   time.Duration
	closeOnce sync.Once
}

// New starts a Dispatcher with the given number of workers and buffer size.
func New(transport Transport, workers, buffer int, timeout time.Duration, log *slog.Logger) *Dispatcher {
	if workers < 1 {
		workers = 1
	}
	if buffer < 1 {
		buffer = 1
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	d := &Dispatcher{
		transport: transport,
		log:       log,
		events:    make(chan pix.CreditEvent, buffer),
		timeout:   timeout,
	}
	for i := 0; i < workers; i++ {
		d.wg.Add(1)
		go d.worker()
	}
	return d
}

// CreditReceived enqueues an event without blocking the caller. If the buffer is
// saturated the event is dropped and logged; notifications are recoverable, a
// blocked request path is not.
func (d *Dispatcher) CreditReceived(_ context.Context, e pix.CreditEvent) {
	select {
	case d.events <- e:
	default:
		d.log.Warn("notification dropped: buffer full",
			"transaction_id", e.TransactionID,
			"account_id", e.AccountID.String(),
		)
	}
}

func (d *Dispatcher) worker() {
	defer d.wg.Done()
	for e := range d.events {
		// Detached context: the originating request is long gone.
		ctx, cancel := context.WithTimeout(context.Background(), d.timeout)
		if err := d.transport.Send(ctx, e); err != nil {
			d.log.Error("notification delivery failed",
				"transport", d.transport.Name(),
				"transaction_id", e.TransactionID,
				"error", err,
			)
		}
		cancel()
	}
}

// Close stops accepting new events and waits for in-flight deliveries to finish.
// Safe to call more than once.
func (d *Dispatcher) Close() {
	d.closeOnce.Do(func() { close(d.events) })
	d.wg.Wait()
}

// LogTransport writes events to the structured logger. It is the default when no
// StreamPulse endpoint is configured, and is handy in development.
type LogTransport struct {
	log *slog.Logger
}

// NewLog builds a LogTransport.
func NewLog(log *slog.Logger) *LogTransport {
	if log == nil {
		log = slog.Default()
	}
	return &LogTransport{log: log}
}

// Send logs the credit event.
func (t *LogTransport) Send(_ context.Context, e pix.CreditEvent) error {
	t.log.Info("credit event",
		"transaction_id", e.TransactionID,
		"account_id", e.AccountID.String(),
		"amount", e.Amount.String(),
		"end_to_end_id", e.EndToEndID,
	)
	return nil
}

// Name identifies the transport in logs.
func (t *LogTransport) Name() string { return "log" }

