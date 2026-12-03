package api

import (
	"context"
	"log/slog"

	"github.com/usememos/memos/core/notification"
	"github.com/usememos/memos/store"
)

func (s *APIService) createInboxWithEmailNotification(ctx context.Context, inbox *store.Inbox) (*store.Inbox, error) {
	createdInbox, err := s.Store.CreateInbox(ctx, inbox)
	if err != nil {
		return nil, err
	}
	s.dispatchInboxEmailNotificationBestEffort(ctx, createdInbox)
	return createdInbox, nil
}

func (s *APIService) dispatchInboxEmailNotificationBestEffort(ctx context.Context, inbox *store.Inbox) {
	var dispatcher *notification.EmailDispatcher
	if s.EmailOutbox != nil {
		dispatcher = notification.NewEmailDispatcherWithOutbox(s.Profile, s.Store, s.EmailOutbox)
	} else {
		dispatcher = notification.NewEmailDispatcher(s.Profile, s.Store, s.NotificationEmailSender)
	}
	if err := dispatcher.DispatchInboxEmail(ctx, inbox); err != nil {
		slog.Warn("Failed to dispatch inbox email notification",
			slog.Any("err", err),
			slog.Int64("inbox_id", int64(inbox.ID)),
			slog.Int64("receiver_id", int64(inbox.ReceiverID)))
	}
}

// ListFailedNotificationEmails returns the queued emails that exhausted their
// retry budget, including the preserved failure reason for each.
func (s *APIService) ListFailedNotificationEmails(ctx context.Context) ([]*store.EmailOutbox, error) {
	if s.EmailOutbox == nil {
		return nil, nil
	}
	status := store.EmailOutboxFailed
	return s.Store.ListEmailOutboxes(ctx, &store.FindEmailOutbox{Status: &status})
}

// RetryFailedNotificationEmail requeues a failed email. A delivered (SENT)
// email is rejected so a retry can never produce a second delivery.
func (s *APIService) RetryFailedNotificationEmail(ctx context.Context, id int32) (*store.EmailOutbox, error) {
	if s.EmailOutbox == nil {
		return nil, nil
	}
	return s.EmailOutbox.Retry(ctx, id)
}
