package api

import (
	"context"
	"log/slog"

	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

// createSpaceHandoverInbox records a SPACE_HANDOVER inbox item. The handover
// itself is already persisted, so a notification failure only loses the inbox
// entry and is logged instead of failing the state transition, mirroring the
// space invitation notification behavior.
func (s *APIService) createSpaceHandoverInbox(ctx context.Context, space *store.Space, sender, receiver *store.User, handover *store.SpaceHandover) {
	if space == nil || sender == nil || receiver == nil || handover == nil {
		return
	}
	if _, err := s.createInboxWithEmailNotification(ctx, &store.Inbox{
		SenderID:   sender.ID,
		ReceiverID: receiver.ID,
		Status:     store.UNREAD,
		Message: &storepb.InboxMessage{
			Type: storepb.InboxMessage_SPACE_HANDOVER,
			Payload: &storepb.InboxMessage_SpaceHandover{
				SpaceHandover: &storepb.InboxMessage_SpaceHandoverPayload{
					SpaceId:    space.ID,
					HandoverId: handover.ID,
				},
			},
		},
	}); err != nil {
		slog.Warn("Failed to create space handover notification",
			slog.Any("err", err),
			slog.Int64("space_id", int64(space.ID)),
			slog.Int64("handover_id", int64(handover.ID)),
			slog.Int64("receiver_id", int64(receiver.ID)))
	}
}

// createSpaceHandoverNotification notifies the named successor that an
// outgoing administrator opened a handover addressed to them.
func (s *APIService) createSpaceHandoverNotification(ctx context.Context, space *store.Space, outgoingAdmin, successor *store.User, handover *store.SpaceHandover) {
	s.createSpaceHandoverInbox(ctx, space, outgoingAdmin, successor, handover)
}

// createSpaceHandoverResultNotification notifies the outgoing administrator
// that the successor accepted or rejected the handover. The successor is the
// sender because they performed the terminal action.
func (s *APIService) createSpaceHandoverResultNotification(ctx context.Context, space *store.Space, handover *store.SpaceHandover, outgoingAdmin, successor *store.User) {
	s.createSpaceHandoverInbox(ctx, space, successor, outgoingAdmin, handover)
}
