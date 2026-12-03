package sqlite

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/usememos/memos/store"
)

func newEmailOutboxDB(t *testing.T) *DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.Exec(`
		CREATE TABLE email_outbox (
			id            INTEGER PRIMARY KEY AUTOINCREMENT,
			created_ts    BIGINT      NOT NULL DEFAULT (strftime('%s', 'now')),
			updated_ts    BIGINT      NOT NULL DEFAULT (strftime('%s', 'now')),
			kind          VARCHAR(32) NOT NULL,
			status        VARCHAR(16) NOT NULL DEFAULT 'PENDING',
			config        TEXT        NOT NULL,
			message       TEXT        NOT NULL,
			attempts      INTEGER     NOT NULL DEFAULT 0,
			max_attempts  INTEGER     NOT NULL DEFAULT 5,
			next_retry_ts BIGINT      NOT NULL DEFAULT 0,
			last_error    TEXT        NOT NULL DEFAULT ''
		);
		CREATE INDEX idx_email_outbox_replay ON email_outbox(status, next_retry_ts);
	`)
	require.NoError(t, err)
	return &DB{db: db}
}

func TestEmailOutboxLifecycle(t *testing.T) {
	ctx := context.Background()
	d := newEmailOutboxDB(t)

	created, err := d.CreateEmailOutbox(ctx, &store.CreateEmailOutbox{
		Kind:        store.EmailOutboxKindMemoComment,
		ConfigJSON:  `{"smtp_host":"smtp.example.com"}`,
		MessageJSON: `{"subject":"hello"}`,
	})
	require.NoError(t, err)
	require.NotZero(t, created.ID)
	require.Equal(t, store.EmailOutboxPending, created.Status)
	require.Equal(t, store.DefaultEmailMaxAttempts, created.MaxAttempts)
	require.Equal(t, store.EmailOutboxKindMemoComment, created.Kind)

	// Due rows are listed while a future-dated row is not.
	future := int64(1 << 62)
	_, err = d.CreateEmailOutbox(ctx, &store.CreateEmailOutbox{
		Kind: store.EmailOutboxKindTest, ConfigJSON: "{}", MessageJSON: "{}", NextRetryTs: future,
	})
	require.NoError(t, err)

	due, err := d.ListEmailOutboxes(ctx, &store.FindEmailOutbox{DueOnly: true})
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, created.ID, due[0].ID)

	// Claim the row and confirm the stored classification is intact.
	sending := store.EmailOutboxSending
	attempts := int32(1)
	require.NoError(t, d.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{
		ID: created.ID, Status: &sending, Attempts: &attempts,
	}))
	claimed, err := d.ListEmailOutboxes(ctx, &store.FindEmailOutbox{Status: &sending})
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	require.Equal(t, store.EmailOutboxKindMemoComment, claimed[0].Kind)

	// A SENDING row is no longer due, so a second worker cannot claim it.
	due, err = d.ListEmailOutboxes(ctx, &store.FindEmailOutbox{DueOnly: true})
	require.NoError(t, err)
	require.Empty(t, due)

	// Failure records the reason and reschedules.
	pending := store.EmailOutboxPending
	nextRetry := store.NowUnixTs() + 30
	errText := "smtp 550 rejected"
	require.NoError(t, d.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{
		ID: created.ID, Status: &pending, LastError: &errText, NextRetryTs: &nextRetry,
	}))
	loaded, err := getEmailOutboxRow(ctx, d, created.ID)
	require.NoError(t, err)
	require.Equal(t, errText, loaded.LastError)
	require.Equal(t, nextRetry, loaded.NextRetryTs)

	// Success marks SENT; SENT rows never appear in the due list.
	sent := store.EmailOutboxSent
	cleared := ""
	require.NoError(t, d.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{
		ID: created.ID, Status: &sent, LastError: &cleared,
	}))
	due, err = d.ListEmailOutboxes(ctx, &store.FindEmailOutbox{DueOnly: true})
	require.NoError(t, err)
	require.Empty(t, due)
}

func TestClaimDueEmailOutboxIsAtomic(t *testing.T) {
	ctx := context.Background()
	d := newEmailOutboxDB(t)

	first, err := d.CreateEmailOutbox(ctx, &store.CreateEmailOutbox{
		Kind: store.EmailOutboxKindMemoComment, ConfigJSON: "{}", MessageJSON: "{}",
	})
	require.NoError(t, err)
	// A future-dated row is not due yet.
	_, err = d.CreateEmailOutbox(ctx, &store.CreateEmailOutbox{
		Kind: store.EmailOutboxKindTest, ConfigJSON: "{}", MessageJSON: "{}", NextRetryTs: 1 << 62,
	})
	require.NoError(t, err)

	claimed, err := d.ClaimDueEmailOutbox(ctx)
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.Equal(t, first.ID, claimed.ID)
	require.Equal(t, store.EmailOutboxSending, claimed.Status)
	require.Equal(t, int32(1), claimed.Attempts)

	// The claimed row no longer matches, so a second claim finds nothing.
	again, err := d.ClaimDueEmailOutbox(ctx)
	require.NoError(t, err)
	require.Nil(t, again)

	// After it is delivered and marked SENT it is never claimable again.
	sent := store.EmailOutboxSent
	require.NoError(t, d.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{ID: first.ID, Status: &sent}))
	again, err = d.ClaimDueEmailOutbox(ctx)
	require.NoError(t, err)
	require.Nil(t, again)
}

func TestEmailOutboxReclaimStuckSending(t *testing.T) {
	ctx := context.Background()
	d := newEmailOutboxDB(t)

	first, err := d.CreateEmailOutbox(ctx, &store.CreateEmailOutbox{
		Kind: store.EmailOutboxKindMemoMention, ConfigJSON: "{}", MessageJSON: "{}",
	})
	require.NoError(t, err)
	second, err := d.CreateEmailOutbox(ctx, &store.CreateEmailOutbox{
		Kind: store.EmailOutboxKindSpaceInvitation, ConfigJSON: "{}", MessageJSON: "{}",
	})
	require.NoError(t, err)

	sending := store.EmailOutboxSending
	for _, id := range []int32{first.ID, second.ID} {
		require.NoError(t, d.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{ID: id, Status: &sending}))
	}

	reclaimed, err := d.ReclaimStuckSendingEmails(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(2), reclaimed)

	// Reclaim is idempotent: a second run finds nothing in SENDING.
	reclaimed, err = d.ReclaimStuckSendingEmails(ctx)
	require.NoError(t, err)
	require.Zero(t, reclaimed)

	due, err := d.ListEmailOutboxes(ctx, &store.FindEmailOutbox{DueOnly: true})
	require.NoError(t, err)
	require.Len(t, due, 2)
}

func TestEmailOutboxUpdateMissingRowErrors(t *testing.T) {
	ctx := context.Background()
	d := newEmailOutboxDB(t)
	sent := store.EmailOutboxSent
	err := d.UpdateEmailOutbox(ctx, &store.UpdateEmailOutbox{ID: 9999, Status: &sent})
	require.Error(t, err)
}

// getEmailOutboxRow reads a row through the driver list path so the test does
// not depend on the store facade.
func getEmailOutboxRow(ctx context.Context, d *DB, id int32) (*store.EmailOutbox, error) {
	rows, err := d.ListEmailOutboxes(ctx, &store.FindEmailOutbox{ID: &id})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, sql.ErrNoRows
	}
	return rows[0], nil
}
