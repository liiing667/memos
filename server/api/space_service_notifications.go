package api

import (
	"context"
	"log/slog"
	"time"

	apipb "github.com/usememos/memos/proto/gen/api"
	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// createSpaceInvitationNotification records the invitation in the invitee's
// inbox. The invitation itself is already persisted, so a failure here only
// loses the notification and is logged instead of failing the request.
func (s *APIService) createSpaceInvitationNotification(ctx context.Context, space *store.Space, inviter *store.User, invitee *store.User) {
	if space == nil || inviter == nil || invitee == nil {
		return
	}
	if _, err := s.createInboxWithEmailNotification(ctx, &store.Inbox{
		SenderID:   inviter.ID,
		ReceiverID: invitee.ID,
		Status:     store.UNREAD,
		Message: &storepb.InboxMessage{
			Type: storepb.InboxMessage_SPACE_INVITATION,
			Payload: &storepb.InboxMessage_SpaceInvitation{
				SpaceInvitation: &storepb.InboxMessage_SpaceInvitationPayload{SpaceId: space.ID},
			},
		},
	}); err != nil {
		slog.Warn("Failed to create space invitation notification",
			slog.Any("err", err),
			slog.Int64("space_id", int64(space.ID)),
			slog.Int64("receiver_id", int64(invitee.ID)))
	}
}

// archiveSpaceInvitationNotifications marks the receiver's notifications for
// the space as handled once the invitation has been accepted.
func (s *APIService) archiveSpaceInvitationNotifications(ctx context.Context, receiverID, spaceID int32) {
	s.forEachSpaceInvitationNotification(ctx, receiverID, spaceID, func(inbox *store.Inbox) error {
		if inbox.Status == store.ARCHIVED {
			return nil
		}
		_, err := s.Store.UpdateInbox(ctx, &store.UpdateInbox{ID: inbox.ID, Status: store.ARCHIVED})
		return err
	})
}

// deleteSpaceInvitationNotifications removes the receiver's notifications for
// the space once the invitation has been declined or revoked. A declined or
// revoked offer leaves nothing the receiver can act on.
func (s *APIService) deleteSpaceInvitationNotifications(ctx context.Context, receiverID, spaceID int32) {
	s.forEachSpaceInvitationNotification(ctx, receiverID, spaceID, func(inbox *store.Inbox) error {
		return s.Store.DeleteInbox(ctx, &store.DeleteInbox{ID: inbox.ID})
	})
}

func (s *APIService) forEachSpaceInvitationNotification(ctx context.Context, receiverID, spaceID int32, apply func(*store.Inbox) error) {
	messageType := storepb.InboxMessage_SPACE_INVITATION
	inboxes, err := s.Store.ListInboxes(ctx, &store.FindInbox{ReceiverID: &receiverID, MessageType: &messageType})
	if err != nil {
		slog.Warn("Failed to list space invitation notifications",
			slog.Any("err", err),
			slog.Int64("space_id", int64(spaceID)),
			slog.Int64("receiver_id", int64(receiverID)))
		return
	}
	for _, inbox := range inboxes {
		if inbox.Message.GetSpaceInvitation().GetSpaceId() != spaceID {
			continue
		}
		if err := apply(inbox); err != nil {
			slog.Warn("Failed to resolve space invitation notification",
				slog.Any("err", err),
				slog.Int64("inbox_id", int64(inbox.ID)),
				slog.Int64("space_id", int64(spaceID)),
				slog.Int64("receiver_id", int64(receiverID)))
		}
	}
}

// spaceInvitationNotificationContext carries the viewer's relationship with
// the spaces referenced by a batch of inbox items. An invitation notification
// is only readable while the viewer holds the pending offer or accepted it.
type spaceInvitationNotificationContext struct {
	spacesByID        map[int32]*store.Space
	pendingBySpaceID  map[int32]store.SpaceMemberRole
	memberBySpaceID   map[int32]store.SpaceMemberRole
	handoversByID     map[int32]*store.SpaceHandover
	handoverUsersByID map[int32]*store.User
}

func (c *spaceInvitationNotificationContext) resolve(spaceID int32) (*store.Space, store.SpaceMemberRole, apipb.UserNotification_SpaceInvitationPayload_InvitationState) {
	if c == nil {
		return nil, "", apipb.UserNotification_SpaceInvitationPayload_STATE_UNSPECIFIED
	}
	space := c.spacesByID[spaceID]
	if space == nil {
		return nil, "", apipb.UserNotification_SpaceInvitationPayload_STATE_UNSPECIFIED
	}
	if role, ok := c.pendingBySpaceID[spaceID]; ok {
		return space, role, apipb.UserNotification_SpaceInvitationPayload_PENDING
	}
	if role, ok := c.memberBySpaceID[spaceID]; ok {
		return space, role, apipb.UserNotification_SpaceInvitationPayload_ACCEPTED
	}
	return nil, "", apipb.UserNotification_SpaceInvitationPayload_STATE_UNSPECIFIED
}

func collectInboxSpaceIDs(inboxes []*store.Inbox) []int32 {
	spaceIDs := make([]int32, 0, len(inboxes))
	seen := make(map[int32]struct{}, len(inboxes))
	for _, inbox := range inboxes {
		if inbox == nil || inbox.Message == nil || inbox.Message.Type != storepb.InboxMessage_SPACE_INVITATION {
			continue
		}
		spaceID := inbox.Message.GetSpaceInvitation().GetSpaceId()
		if spaceID <= 0 {
			continue
		}
		if _, ok := seen[spaceID]; ok {
			continue
		}
		seen[spaceID] = struct{}{}
		spaceIDs = append(spaceIDs, spaceID)
	}
	return spaceIDs
}

// collectInboxHandoverRefs returns the handover ids and their space ids
// referenced by SPACE_HANDOVER inbox items.
func collectInboxHandoverRefs(inboxes []*store.Inbox) (handoverIDs []int32, spaceIDs []int32) {
	seenHandovers := make(map[int32]struct{})
	seenSpaces := make(map[int32]struct{})
	for _, inbox := range inboxes {
		if inbox == nil || inbox.Message == nil || inbox.Message.Type != storepb.InboxMessage_SPACE_HANDOVER {
			continue
		}
		payload := inbox.Message.GetSpaceHandover()
		if payload == nil {
			continue
		}
		if payload.GetHandoverId() > 0 {
			if _, ok := seenHandovers[payload.HandoverId]; !ok {
				seenHandovers[payload.HandoverId] = struct{}{}
				handoverIDs = append(handoverIDs, payload.HandoverId)
			}
		}
		if payload.GetSpaceId() > 0 {
			if _, ok := seenSpaces[payload.SpaceId]; !ok {
				seenSpaces[payload.SpaceId] = struct{}{}
				spaceIDs = append(spaceIDs, payload.SpaceId)
			}
		}
	}
	return handoverIDs, spaceIDs
}

func (s *APIService) loadSpaceInvitationNotificationContext(ctx context.Context, viewer *store.User, inboxes []*store.Inbox) (*spaceInvitationNotificationContext, error) {
	result := &spaceInvitationNotificationContext{
		spacesByID:        map[int32]*store.Space{},
		pendingBySpaceID:  map[int32]store.SpaceMemberRole{},
		memberBySpaceID:   map[int32]store.SpaceMemberRole{},
		handoversByID:     map[int32]*store.SpaceHandover{},
		handoverUsersByID: map[int32]*store.User{},
	}
	spaceIDs := collectInboxSpaceIDs(inboxes)
	if viewer == nil {
		return result, nil
	}

	if len(spaceIDs) > 0 {
		spaces, err := s.Store.ListSpaces(ctx, &store.FindSpace{IDList: spaceIDs})
		if err != nil {
			return nil, err
		}
		for _, space := range spaces {
			result.spacesByID[space.ID] = space
		}
	}
	invitations, err := s.Store.ListSpaceInvitations(ctx, &store.FindSpaceInvitation{UserID: &viewer.ID, ViewerUserID: &viewer.ID})
	if err != nil {
		return nil, err
	}
	for _, invitation := range invitations {
		result.pendingBySpaceID[invitation.SpaceID] = invitation.Role
	}
	members, err := s.Store.ListSpaceMembers(ctx, &store.FindSpaceMember{UserID: &viewer.ID, ViewerUserID: &viewer.ID})
	if err != nil {
		return nil, err
	}
	for _, member := range members {
		result.memberBySpaceID[member.SpaceID] = member.Role
	}

	handoverIDs, handoverSpaceIDs := collectInboxHandoverRefs(inboxes)
	if len(handoverIDs) > 0 {
		handovers, err := s.Store.ListSpaceHandovers(ctx, &store.FindSpaceHandover{IDList: handoverIDs})
		if err != nil {
			return nil, err
		}
		partyIDs := map[int32]struct{}{}
		for _, handover := range handovers {
			result.handoversByID[handover.ID] = handover
			partyIDs[handover.FromUserID] = struct{}{}
			partyIDs[handover.ToUserID] = struct{}{}
			if _, ok := result.spacesByID[handover.SpaceID]; !ok {
				handoverSpaceIDs = append(handoverSpaceIDs, handover.SpaceID)
			}
		}
		partyIDList := make([]int32, 0, len(partyIDs))
		for id := range partyIDs {
			partyIDList = append(partyIDList, id)
		}
		partyUsers, err := s.Store.ListUsers(ctx, &store.FindUser{IDList: partyIDList})
		if err != nil {
			return nil, err
		}
		for _, user := range partyUsers {
			result.handoverUsersByID[user.ID] = user
		}
	}
	if len(handoverSpaceIDs) > 0 {
		// Deduplicate space ids before loading.
		seen := map[int32]struct{}{}
		ids := make([]int32, 0, len(handoverSpaceIDs))
		for _, id := range handoverSpaceIDs {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
		spaces, err := s.Store.ListSpaces(ctx, &store.FindSpace{IDList: ids})
		if err != nil {
			return nil, err
		}
		for _, space := range spaces {
			result.spacesByID[space.ID] = space
		}
	}
	return result, nil
}

// convertSpaceInvitationNotificationPayload returns nil when the viewer no
// longer holds a pending or accepted invitation for the space, so the
// notification fails closed without leaking Space metadata.
func convertSpaceInvitationNotificationPayload(inbox *store.Inbox, viewer *store.User, spaceContext *spaceInvitationNotificationContext) *apipb.UserNotification_SpaceInvitationPayload {
	if inbox == nil || inbox.Message == nil || viewer == nil {
		return nil
	}
	space, role, state := spaceContext.resolve(inbox.Message.GetSpaceInvitation().GetSpaceId())
	if space == nil || state == apipb.UserNotification_SpaceInvitationPayload_STATE_UNSPECIFIED {
		return nil
	}
	convertedRole := convertSpaceMemberRoleFromStore(role)
	if convertedRole == apipb.SpaceMember_ROLE_UNSPECIFIED {
		return nil
	}
	return &apipb.UserNotification_SpaceInvitationPayload{
		SpaceInvitation: buildSpaceInvitationName(space.UID, viewer.Username),
		Space:           convertSpaceMetadataFromStore(space),
		Role:            convertedRole,
		State:           state,
	}
}

// convertSpaceHandoverNotificationPayload builds the API payload for a
// SPACE_HANDOVER inbox item. The state is resolved from the persisted
// handover record at read time, so the inbox always agrees with the members
// page and the authorization checks. It returns nil when the viewer may not
// see the handover or the referenced record is gone, failing closed.
func convertSpaceHandoverNotificationPayload(inbox *store.Inbox, viewer *store.User, spaceContext *spaceInvitationNotificationContext) *apipb.UserNotification_SpaceHandoverPayload {
	if inbox == nil || inbox.Message == nil || viewer == nil || spaceContext == nil {
		return nil
	}
	ref := inbox.Message.GetSpaceHandover()
	if ref == nil {
		return nil
	}
	handover := spaceContext.handoversByID[ref.GetHandoverId()]
	if handover == nil {
		return nil
	}
	space := spaceContext.spacesByID[handover.SpaceID]
	if space == nil {
		return nil
	}
	isParty := handover.FromUserID == viewer.ID || handover.ToUserID == viewer.ID
	isAdministrator := spaceContext.memberBySpaceID[handover.SpaceID] == store.SpaceMemberRoleAdmin
	if !isParty && !isAdministrator {
		return nil
	}
	payload := &apipb.UserNotification_SpaceHandoverPayload{
		SpaceHandover: buildSpaceHandoverName(space.UID, handover.UID),
		Space:         convertSpaceMetadataFromStore(space),
		State:         convertSpaceHandoverStatusFromStore(handover.Status),
		CreateTime:    timestamppb.New(time.Unix(handover.CreatedTs, 0)),
	}
	if user := spaceContext.handoverUsersByID[handover.FromUserID]; user != nil {
		payload.FromUser = BuildUserName(user.Username)
	}
	if user := spaceContext.handoverUsersByID[handover.ToUserID]; user != nil {
		payload.ToUser = BuildUserName(user.Username)
	}
	if handover.ResolvedTs > 0 {
		payload.ResolveTime = timestamppb.New(time.Unix(handover.ResolvedTs, 0))
	}
	return payload
}

// handoverNotificationAccessible reports whether the viewer may read the
// handover referenced by an inbox item.
func (c *spaceInvitationNotificationContext) handoverNotificationAccessible(inbox *store.Inbox, viewer *store.User) bool {
	if c == nil || inbox == nil || inbox.Message == nil || viewer == nil {
		return false
	}
	ref := inbox.Message.GetSpaceHandover()
	if ref == nil {
		return false
	}
	handover := c.handoversByID[ref.GetHandoverId()]
	if handover == nil || c.spacesByID[handover.SpaceID] == nil {
		return false
	}
	isParty := handover.FromUserID == viewer.ID || handover.ToUserID == viewer.ID
	isAdministrator := c.memberBySpaceID[handover.SpaceID] == store.SpaceMemberRoleAdmin
	return isParty || isAdministrator
}
