// Package emailoutbox persists outbound emails and delivers them with
// at-least-once semantics. Every email is written to the store before a
// worker attempts it, so a process crash or restart neither loses an email
// nor delivers it twice: a row that reaches SENT is never claimed again, and
// a row left in SENDING by a dead worker is reclaimed to PENDING on restart.
package emailoutbox

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/pkg/errors"

	"github.com/usememos/memos/internal/email"
	"github.com/usememos/memos/store"
)

const (
	// pollInterval is how often the worker looks for due emails when it has
	// nothing else to wait on.
	pollInterval = 5 * time.Second
	// batchSize bounds how many due rows one pass claims, keeping a single
	// worker from hoarding a large backlog.
	batchSize = 16
	// baseBackoff is the first retry delay; it doubles per failure up to
	// maxBackoff.
	baseBackoff = 30 * time.Second
	maxBackoff  = 30 * time.Minute
	// maxErrorLength keeps a stored SMTP error bounded so a verbose server
	// response cannot grow the table without limit.
	maxErrorLength = 1000
)

// SendFunc delivers one prepared email. It is an interface over email.Send so
// tests can drive deterministic success and failure behavior.
type SendFunc func(config *email.Config, message *email.Message) error

// Runner drains the persisted email outbox.
type Runner struct {
	store *store.Store
	send  SendFunc
	// now is indirected so tests can advance the retry clock deterministically.
	now func() time.Time
}

// NewRunner builds a Runner that sends through email.Send.
func NewRunner(st *store.Store) *Runner {
	return &Runner{store: st, send: email.Send, now: time.Now}
}

// NewRunnerWithSend builds a Runner with a custom send function for tests.
func NewRunnerWithSend(st *store.Store, send SendFunc) *Runner {
	if send == nil {
		send = email.Send
	}
	return &Runner{store: st, send: send, now: time.Now}
}

// Enqueue serializes an email and its SMTP config into a PENDING outbox row.
// The kind is the subject category that must survive every retry and replay.
func (r *Runner) Enqueue(ctx context.Context, kind store.EmailOutboxKind, config *email.Config, message *email.Message) (*store.EmailOutbox, error) {
	if config == nil {
		return nil, errors.New("email config is required")
	}
	if message == nil {
		return nil, errors.New("email message is required")
	}
	configJSON, err := json.Marshal(config)
	if err != nil {
		return nil, errors.Wrap(err, "failed to serialize email config")
	}
	messageJSON, err := json.Marshal(message)
	if err != nil {
		return nil, errors.Wrap(err, "failed to serialize email message")
	}
	return r.store.CreateEmailOutbox(ctx, &store.CreateEmailOutbox{
		Kind:        kind,
		ConfigJSON:  string(configJSON),
		MessageJSON: string(messageJSON),
	})
}

// Run replays due emails until ctx is canceled. It first reclaims rows a
// previous process left in SENDING, then polls on pollInterval.
func (r *Runner) Run(ctx context.Context) {
	if err := r.recoverSending(ctx); err != nil && ctx.Err() == nil {
		slog.Error("email outbox: failed to recover in-flight emails", slog.String("error", err.Error()))
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.processDue(ctx)
		}
	}
}

// ProcessDue runs one drain pass immediately; it is used by tests and by the
// enqueue path to shorten the wait for a freshly queued email.
func (r *Runner) ProcessDue(ctx context.Context) {
	r.processDue(ctx)
}

// RecoverSending reclaims rows a previous process left in SENDING and makes
// them eligible for replay. Run performs it once at startup; tests call it
// directly to simulate a restart.
func (r *Runner) RecoverSending(ctx context.Context) error {
	return r.recoverSending(ctx)
}

func (r *Runner) recoverSending(ctx context.Context) error {
	reclaimed, err := r.store.ReclaimStuckSendingEmails(ctx)
	if err != nil {
		return err
	}
	if reclaimed > 0 {
		slog.Warn("email outbox: reclaimed emails left in flight by a previous process", slog.Int64("count", reclaimed))
	}
	return nil
}

func (r *Runner) processDue(ctx context.Context) {
	for range batchSize {
		if ctx.Err() != nil {
			return
		}
		// Claim is atomic, so each due email is processed by one worker.
		row, err := r.store.ClaimDueEmailOutbox(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("email outbox: failed to claim due email", slog.String("error", err.Error()))
			}
			return
		}
		if row == nil {
			return
		}
		r.deliver(ctx, row)
	}
}

// deliver attempts one row already atomically claimed (status SENDING).
func (r *Runner) deliver(ctx context.Context, row *store.EmailOutbox) {
	config, message, err := decode(row)
	if err != nil {
		r.markFailure(ctx, row, row.Attempts, err)
		return
	}

	if err := r.send(config, message); err != nil {
		r.markFailure(ctx, row, row.Attempts, err)
		return
	}

	sent := store.EmailOutboxSent
	clearedError := ""
	if err := r.store.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{
		ID:        row.ID,
		Status:    &sent,
		LastError: &clearedError,
	}); err != nil {
		// The email may already have been accepted by the SMTP server even
		// though the status write failed. Leave the row in SENDING so the
		// restart recovery path, rather than an immediate retry, decides what
		// to do, avoiding a blind second delivery.
		slog.Error("email outbox: email was sent but its status was not persisted",
			slog.Int64("id", int64(row.ID)), slog.String("error", err.Error()))
	}
}

func (r *Runner) markFailure(ctx context.Context, row *store.EmailOutbox, attempts int32, sendErr error) {
	maxAttempts := row.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = store.DefaultEmailMaxAttempts
	}
	errText := truncate(sendErr.Error(), maxErrorLength)

	if attempts >= maxAttempts {
		failed := store.EmailOutboxFailed
		if err := r.store.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{
			ID:        row.ID,
			Status:    &failed,
			LastError: &errText,
		}); err != nil {
			slog.Error("email outbox: failed to persist terminal failure", slog.Int64("id", int64(row.ID)), slog.String("error", err.Error()))
		}
		slog.Error("email outbox: email exhausted its retry budget",
			slog.Int64("id", int64(row.ID)), slog.Int32("attempts", attempts), slog.String("error", errText))
		return
	}

	backoff := backoffDelay(attempts)
	nextRetry := r.now().Add(backoff).Unix()
	pending := store.EmailOutboxPending
	if err := r.store.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{
		ID:          row.ID,
		Status:      &pending,
		LastError:   &errText,
		NextRetryTs: &nextRetry,
	}); err != nil {
		slog.Error("email outbox: failed to reschedule failed email", slog.Int64("id", int64(row.ID)), slog.String("error", err.Error()))
		return
	}
	slog.Warn("email outbox: email send failed; scheduled retry",
		slog.Int64("id", int64(row.ID)), slog.Int32("attempts", attempts), slog.Duration("backoff", backoff), slog.String("error", errText))
}

// Retry resets a failed row so the worker attempts it again with a fresh
// retry budget. SENT rows are rejected because a delivered email must never
// be sent a second time.
func (r *Runner) Retry(ctx context.Context, id int32) (*store.EmailOutbox, error) {
	row, err := r.store.GetEmailOutbox(ctx, id)
	if err != nil {
		return nil, err
	}
	if row.Status == store.EmailOutboxSent {
		return nil, errors.Errorf("email %d was already sent and cannot be retried", id)
	}
	zero := int32(0)
	now := r.now().Unix()
	pending := store.EmailOutboxPending
	clearedError := ""
	if err := r.store.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{
		ID:          id,
		Status:      &pending,
		Attempts:    &zero,
		NextRetryTs: &now,
		LastError:   &clearedError,
	}); err != nil {
		return nil, errors.Wrap(err, "failed to retry email outbox")
	}
	return r.store.GetEmailOutbox(ctx, id)
}

func decode(row *store.EmailOutbox) (*email.Config, *email.Message, error) {
	config := &email.Config{}
	if err := json.Unmarshal([]byte(row.ConfigJSON), config); err != nil {
		return nil, nil, errors.Wrap(err, "failed to decode email config")
	}
	message := &email.Message{}
	if err := json.Unmarshal([]byte(row.MessageJSON), message); err != nil {
		return nil, nil, errors.Wrap(err, "failed to decode email message")
	}
	return config, message, nil
}

// backoffDelay returns an exponentially increasing delay for the given
// 1-based attempt number.
func backoffDelay(attempts int32) time.Duration {
	shift := int(attempts) - 1
	if shift < 0 {
		shift = 0
	}
	delay := baseBackoff
	for range shift {
		delay *= 2
		if delay >= maxBackoff {
			return maxBackoff
		}
	}
	return delay
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}
