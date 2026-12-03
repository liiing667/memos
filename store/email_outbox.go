package store

import (
	"context"
	"time"

	"github.com/pkg/errors"
)

// DefaultEmailMaxAttempts is applied when a queued email does not specify its
// own retry budget.
const DefaultEmailMaxAttempts = 5

// NowUnixTs returns the current unix timestamp, centralized so tests and the
// drivers agree on the clock used for retry scheduling.
func NowUnixTs() int64 {
	return time.Now().Unix()
}

// EmailOutboxStatus is the delivery state of a queued email.
type EmailOutboxStatus string

const (
	// EmailOutboxPending waits for a worker to claim it.
	EmailOutboxPending EmailOutboxStatus = "PENDING"
	// EmailOutboxSending is claimed by a worker. A row left in this state by
	// a crashed process is reclaimed as pending on the next replay, so a
	// restart never strands or silently drops an email.
	EmailOutboxSending EmailOutboxStatus = "SENDING"
	// EmailOutboxSent was delivered successfully and is never retried.
	EmailOutboxSent EmailOutboxStatus = "SENT"
	// EmailOutboxFailed hit a permanent or exhaustion condition; it stays in
	// the table with its last error so an operator can inspect and retry it.
	EmailOutboxFailed EmailOutboxStatus = "FAILED"
)

// EmailOutboxKind classifies why an email was queued. The original category
// travels with the row through every retry, so queue replay keeps the same
// subject classification the email was created with.
type EmailOutboxKind string

const (
	// EmailOutboxKindTest is the admin test email.
	EmailOutboxKindTest EmailOutboxKind = "TEST"
	// EmailOutboxKindMemoComment is a memo comment notification.
	EmailOutboxKindMemoComment EmailOutboxKind = "MEMO_COMMENT"
	// EmailOutboxKindMemoMention is a memo mention notification.
	EmailOutboxKindMemoMention EmailOutboxKind = "MEMO_MENTION"
	// EmailOutboxKindSpaceInvitation is a Space invitation notification.
	EmailOutboxKindSpaceInvitation EmailOutboxKind = "SPACE_INVITATION"
	// EmailOutboxKindOther covers emails without a more specific category.
	EmailOutboxKindOther EmailOutboxKind = "OTHER"
)

// EmailOutbox is one persisted email delivery attempt. The serialized SMTP
// configuration and message make every row self-contained, so a worker can
// replay it after a restart without rebuilding it from volatile state.
type EmailOutbox struct {
	ID int32
	// CreatedTs is when the email entered the queue.
	CreatedTs int64
	// UpdatedTs is the last status change.
	UpdatedTs int64
	// Kind is the original subject category, retained across retries.
	Kind EmailOutboxKind
	// Status is the current delivery state.
	Status EmailOutboxStatus
	// ConfigJSON is the serialized email.Config used for this delivery.
	ConfigJSON string
	// MessageJSON is the serialized email.Message, including attachments.
	MessageJSON string
	// Attempts counts send attempts, including the one in progress.
	Attempts int32
	// MaxAttempts bounds retries; zero means the store default applies.
	MaxAttempts int32
	// NextRetryTs is the earliest unix timestamp a worker may claim the row.
	NextRetryTs int64
	// LastError holds the most recent failure message and is preserved until
	// a later attempt overwrites it.
	LastError string
}

// CreateEmailOutbox enqueues a new email in the PENDING state.
type CreateEmailOutbox struct {
	Kind        EmailOutboxKind
	ConfigJSON  string
	MessageJSON string
	MaxAttempts int32
	// NextRetryTs lets the caller schedule the first attempt; zero means due
	// immediately.
	NextRetryTs int64
}

// FindEmailOutbox filters queued emails.
type FindEmailOutbox struct {
	ID     *int32
	Status *EmailOutboxStatus
	Kind   *EmailOutboxKind
	// DueOnly restricts the list to PENDING rows whose NextRetryTs is due.
	DueOnly bool
	Limit   *int
}

// UpdateEmailOutbox mutates the delivery state of a queued email.
type UpdateEmailOutbox struct {
	ID int32
	// Status, when non-empty, transitions the row.
	Status *EmailOutboxStatus
	// Attempts, when non-nil, replaces the attempt counter.
	Attempts *int32
	// NextRetryTs, when non-nil, reschedules the next attempt.
	NextRetryTs *int64
	// LastError, when non-nil, records a failure; an empty string clears it.
	LastError *string
}

// CreateEmailOutbox persists a new queued email.
func (s *Store) CreateEmailOutbox(ctx context.Context, create *CreateEmailOutbox) (*EmailOutbox, error) {
	if create == nil {
		return nil, errors.New("email outbox create is required")
	}
	if create.Kind == "" {
		return nil, errors.New("email outbox kind is required")
	}
	if create.ConfigJSON == "" || create.MessageJSON == "" {
		return nil, errors.New("email outbox needs serialized config and message")
	}
	return s.driver.CreateEmailOutbox(ctx, create)
}

// ListEmailOutboxes lists queued emails matching the filter.
func (s *Store) ListEmailOutboxes(ctx context.Context, find *FindEmailOutbox) ([]*EmailOutbox, error) {
	if find == nil {
		find = &FindEmailOutbox{}
	}
	return s.driver.ListEmailOutboxes(ctx, find)
}

// GetEmailOutbox loads one queued email by ID.
func (s *Store) GetEmailOutbox(ctx context.Context, id int32) (*EmailOutbox, error) {
	find := &FindEmailOutbox{ID: &id}
	rows, err := s.driver.ListEmailOutboxes(ctx, find)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.Errorf("email outbox %d not found", id)
	}
	return rows[0], nil
}

// UpdateEmailOutbox applies a delivery state change.
func (s *Store) UpdateEmailOutbox(ctx context.Context, update *UpdateEmailOutbox) error {
	if update == nil || update.ID == 0 {
		return errors.New("email outbox update needs an ID")
	}
	return s.driver.UpdateEmailOutbox(ctx, update)
}

// ClaimDueEmailOutbox atomically claims the next due PENDING email, moving it
// to SENDING and incrementing the attempt counter. It returns nil when no
// email is currently due.
func (s *Store) ClaimDueEmailOutbox(ctx context.Context) (*EmailOutbox, error) {
	return s.driver.ClaimDueEmailOutbox(ctx)
}

// ReclaimStuckSendingEmails returns rows still marked SENDING to PENDING so a
// worker that died mid-send is retried after a restart. It returns the number
// of reclaimed rows.
func (s *Store) ReclaimStuckSendingEmails(ctx context.Context) (int64, error) {
	return s.driver.ReclaimStuckSendingEmails(ctx)
}
