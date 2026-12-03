package test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/usememos/memos/core/emailoutbox"
	"github.com/usememos/memos/internal/email"
	"github.com/usememos/memos/store"
)

// enableEmailOutbox swaps the in-memory sender for a persistent outbox driven
// by the provided send function and returns the runner for direct draining.
func (ts *TestService) enableEmailOutbox(send emailoutbox.SendFunc) *emailoutbox.Runner {
	runner := emailoutbox.NewRunnerWithSend(ts.Store, send)
	ts.Service.EmailOutbox = runner
	return runner
}

func TestNotificationEmailOutboxDeliversOnceAndPreservesKind(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	var sends int
	var captured *email.Message
	runner := ts.enableEmailOutbox(func(config *email.Config, message *email.Message) error {
		sends++
		captured = message
		return nil
	})

	config := &email.Config{SMTPHost: "smtp.example.com", SMTPPort: 587, FromEmail: "bot@example.com"}
	message := &email.Message{
		To:      []string{"owner@example.com"},
		Subject: "[Memos] commenter commented on your memo",
		Body:    "notification body",
	}
	row, err := runner.Enqueue(ctx, store.EmailOutboxKindMemoComment, config, message)
	require.NoError(t, err)
	require.Equal(t, store.EmailOutboxKindMemoComment, row.Kind)

	runner.ProcessDue(ctx)
	require.Equal(t, 1, sends)
	require.NotNil(t, captured)
	require.Equal(t, message.Subject, captured.Subject)
	require.Equal(t, []string{"owner@example.com"}, captured.To)

	// Replaying must not deliver a SENT email a second time.
	runner.ProcessDue(ctx)
	require.Equal(t, 1, sends)

	stored, err := ts.Store.GetEmailOutbox(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, store.EmailOutboxSent, stored.Status)
	require.Equal(t, store.EmailOutboxKindMemoComment, stored.Kind)

	// A SENT email cannot be retried into a second delivery.
	_, err = runner.Retry(ctx, row.ID)
	require.Error(t, err)
}

func TestNotificationEmailOutboxRetriesAndKeepsFailureReason(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	var sends int
	runner := ts.enableEmailOutbox(func(config *email.Config, message *email.Message) error {
		sends++
		if sends == 1 {
			return errors.New("smtp 421 try again later")
		}
		return nil
	})

	config := &email.Config{SMTPHost: "smtp.example.com", SMTPPort: 587, FromEmail: "bot@example.com"}
	message := &email.Message{To: []string{"owner@example.com"}, Subject: "mention", Body: "body"}
	row, err := runner.Enqueue(ctx, store.EmailOutboxKindMemoMention, config, message)
	require.NoError(t, err)

	runner.ProcessDue(ctx)
	require.Equal(t, 1, sends)
	failed, err := ts.Store.GetEmailOutbox(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, store.EmailOutboxPending, failed.Status)
	require.Equal(t, "smtp 421 try again later", failed.LastError)
	require.Positive(t, failed.NextRetryTs)

	// Before the backoff elapses the row is not due, so no second attempt.
	runner.ProcessDue(ctx)
	require.Equal(t, 1, sends)

	// Force the row due; the retry succeeds and the failure reason clears.
	require.NoError(t, ts.Store.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{
		ID: row.ID, NextRetryTs: int64Ptr(0),
	}))
	runner.ProcessDue(ctx)
	require.Equal(t, 2, sends)
	sent, err := ts.Store.GetEmailOutbox(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, store.EmailOutboxSent, sent.Status)
	require.Empty(t, sent.LastError)
}

func TestFailedEmailCanBeManuallyRetried(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	var sends int
	runner := ts.enableEmailOutbox(func(config *email.Config, message *email.Message) error {
		sends++
		// Fail until an operator retry resets the budget.
		return errors.New("permanent rejection")
	})

	config := &email.Config{SMTPHost: "smtp.example.com", SMTPPort: 587, FromEmail: "bot@example.com"}
	message := &email.Message{To: []string{"owner@example.com"}, Subject: "invite", Body: "body"}
	row, err := runner.Enqueue(ctx, store.EmailOutboxKindSpaceInvitation, config, message)
	require.NoError(t, err)

	// Drive the row to its terminal FAILED state.
	for range row.MaxAttempts {
		runner.ProcessDue(ctx)
		require.NoError(t, ts.Store.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{
			ID: row.ID, NextRetryTs: int64Ptr(0),
		}))
	}
	terminal, err := ts.Store.GetEmailOutbox(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, store.EmailOutboxFailed, terminal.Status)
	require.Equal(t, "permanent rejection", terminal.LastError)

	failed, err := ts.Service.ListFailedNotificationEmails(ctx)
	require.NoError(t, err)
	require.Len(t, failed, 1)

	// Operator retry resets the row while keeping the original kind.
	reset, err := ts.Service.RetryFailedNotificationEmail(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, store.EmailOutboxPending, reset.Status)
	require.Equal(t, int32(0), reset.Attempts)
	require.Equal(t, store.EmailOutboxKindSpaceInvitation, reset.Kind)
}

func int64Ptr(v int64) *int64 {
	return &v
}

func TestRestartReclaimsInFlightEmailAndDeliversOnce(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	var sends int
	runner := ts.enableEmailOutbox(func(config *email.Config, message *email.Message) error {
		sends++
		return nil
	})

	config := &email.Config{SMTPHost: "smtp.example.com", SMTPPort: 587, FromEmail: "bot@example.com"}
	message := &email.Message{To: []string{"owner@example.com"}, Subject: "invite", Body: "body"}
	row, err := runner.Enqueue(ctx, store.EmailOutboxKindSpaceInvitation, config, message)
	require.NoError(t, err)

	// Simulate a worker that claimed the row (SENDING) then crashed.
	sending := store.EmailOutboxSending
	require.NoError(t, ts.Store.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{ID: row.ID, Status: &sending}))

	// A restart reclaims the stuck row and delivers it exactly once.
	require.NoError(t, runner.RecoverSending(ctx))
	runner.ProcessDue(ctx)
	require.Equal(t, 1, sends)

	stored, err := ts.Store.GetEmailOutbox(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, store.EmailOutboxSent, stored.Status)
	require.Equal(t, store.EmailOutboxKindSpaceInvitation, stored.Kind)

	// Replay after the successful delivery never sends again.
	runner.ProcessDue(ctx)
	require.Equal(t, 1, sends)
}
