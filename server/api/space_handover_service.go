package api

import (
	"context"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/store"
)

func buildSpaceHandoverName(spaceUID, handoverUID string) string {
	return buildSpaceName(spaceUID) + "/" + SpaceHandoverNamePrefix + handoverUID
}

func convertSpaceHandoverStatusFromStore(status store.SpaceHandoverStatus) apipb.SpaceHandover_Status {
	switch status {
	case store.SpaceHandoverStatusPending:
		return apipb.SpaceHandover_PENDING
	case store.SpaceHandoverStatusAccepted:
		return apipb.SpaceHandover_ACCEPTED
	case store.SpaceHandoverStatusRejected:
		return apipb.SpaceHandover_REJECTED
	case store.SpaceHandoverStatusCancelled:
		return apipb.SpaceHandover_CANCELLED
	default:
		return apipb.SpaceHandover_STATUS_UNSPECIFIED
	}
}

func convertSpaceHandoverFromStore(space *store.Space, fromUser, toUser *store.User, handover *store.SpaceHandover) *apipb.SpaceHandover {
	if space == nil || handover == nil {
		return nil
	}
	converted := &apipb.SpaceHandover{
		Name:        buildSpaceHandoverName(space.UID, handover.UID),
		Space:       buildSpaceName(space.UID),
		Status:      convertSpaceHandoverStatusFromStore(handover.Status),
		SpaceDetail: convertSpaceMetadataFromStore(space),
		CreateTime:  timestamppb.New(time.Unix(handover.CreatedTs, 0)),
	}
	if fromUser != nil {
		converted.FromUser = BuildUserName(fromUser.Username)
	}
	if toUser != nil {
		converted.ToUser = BuildUserName(toUser.Username)
	}
	if handover.ResolvedTs > 0 {
		converted.ResolveTime = timestamppb.New(time.Unix(handover.ResolvedTs, 0))
	}
	return converted
}

// resolveSpaceHandoverResource resolves a handover by resource name and
// authorizes the viewer as either a party (outgoing admin or named successor)
// or an active administrator of the handover's Space. Unknown or inaccessible
// handovers are reported as not found so existence is not leaked.
func (s *APIService) resolveSpaceHandoverResource(ctx context.Context, name string, currentUser *store.User) (*store.Space, *store.SpaceHandover, *store.SpaceMember, error) {
	spaceUID, handoverUID, err := ExtractSpaceHandoverTokensFromName(name)
	if err != nil {
		return nil, nil, nil, status.Errorf(codes.InvalidArgument, "invalid space handover name: %v", err)
	}
	space, err := s.Store.GetSpace(ctx, &store.FindSpace{UID: &spaceUID})
	if err != nil {
		return nil, nil, nil, status.Errorf(codes.Internal, "failed to get space: %v", err)
	}
	if space == nil {
		return nil, nil, nil, status.Error(codes.NotFound, "space handover not found")
	}
	handover, err := s.Store.GetSpaceHandover(ctx, &store.FindSpaceHandover{UID: &handoverUID})
	if err != nil {
		return nil, nil, nil, status.Errorf(codes.Internal, "failed to get space handover: %v", err)
	}
	if handover == nil || handover.SpaceID != space.ID {
		return nil, nil, nil, status.Error(codes.NotFound, "space handover not found")
	}
	callerMembership, err := s.Store.GetSpaceMember(ctx, &store.FindSpaceMember{SpaceID: &space.ID, UserID: &currentUser.ID})
	if err != nil {
		return nil, nil, nil, status.Errorf(codes.Internal, "failed to get space membership: %v", err)
	}
	isParty := handover.FromUserID == currentUser.ID || handover.ToUserID == currentUser.ID
	isAdministrator := callerMembership != nil && callerMembership.Role == store.SpaceMemberRoleAdmin
	if !isParty && !isAdministrator {
		return nil, nil, nil, status.Error(codes.NotFound, "space handover not found")
	}
	return space, handover, callerMembership, nil
}

func (s *APIService) loadHandoverPartyUsers(ctx context.Context, handovers []*store.SpaceHandover) map[int32]*store.User {
	userIDSet := map[int32]struct{}{}
	for _, h := range handovers {
		if h == nil {
			continue
		}
		userIDSet[h.FromUserID] = struct{}{}
		userIDSet[h.ToUserID] = struct{}{}
	}
	ids := make([]int32, 0, len(userIDSet))
	for id := range userIDSet {
		ids = append(ids, id)
	}
	users, err := s.Store.ListUsers(ctx, &store.FindUser{IDList: ids})
	if err != nil {
		return map[int32]*store.User{}
	}
	usersByID := make(map[int32]*store.User, len(users))
	for _, user := range users {
		usersByID[user.ID] = user
	}
	return usersByID
}

// CreateSpaceHandover opens a tracked transfer to an active regular member of
// the caller's Space. The outgoing administrator identity is frozen on the
// record; their role is untouched until the successor accepts.
func (s *APIService) CreateSpaceHandover(ctx context.Context, request *apipb.CreateSpaceHandoverRequest) (*apipb.SpaceHandover, error) {
	currentUser, err := s.requireCurrentSpaceUser(ctx)
	if err != nil {
		return nil, err
	}
	if request.GetSpaceHandover() == nil {
		return nil, status.Error(codes.InvalidArgument, "space handover is required")
	}
	space, callerMembership, err := s.resolveMemberSpace(ctx, request.Parent, currentUser)
	if err != nil {
		return nil, err
	}
	if err := requireSpaceAdministrator(callerMembership); err != nil {
		return nil, err
	}
	targetUsername, err := parseUsernameFromName(request.SpaceHandover.GetToUser())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid handover successor: %v", err)
	}
	targetUser, err := s.Store.GetUser(ctx, &store.FindUser{Username: &targetUsername})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get handover successor: %v", err)
	}
	if targetUser == nil {
		return nil, status.Error(codes.NotFound, "successor user not found")
	}
	if targetUser.RowStatus != store.Normal {
		return nil, status.Error(codes.FailedPrecondition, "only active users can receive a space handover")
	}
	targetMembership, err := s.Store.GetSpaceMember(ctx, &store.FindSpaceMember{SpaceID: &space.ID, UserID: &targetUser.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to resolve successor membership: %v", err)
	}
	if targetMembership == nil || !targetMembership.Role.IsActiveMember() {
		// A user who is not an ACTIVE member of THIS Space cannot be handed the
		// Space; this is the cross-space escalation boundary.
		return nil, status.Error(codes.FailedPrecondition, "the handover successor must be an active member of this space")
	}
	if targetMembership.Role == store.SpaceMemberRoleAdmin {
		return nil, status.Error(codes.FailedPrecondition, "the successor is already a space administrator")
	}
	if request.SpaceHandover.GetName() != "" {
		return nil, status.Error(codes.InvalidArgument, "space handover name is assigned by the server")
	}

	created, err := s.Store.CreateSpaceHandover(ctx, &store.CreateSpaceHandover{
		UID:        uuid.NewString(),
		SpaceID:    space.ID,
		FromUserID: currentUser.ID,
		ToUserID:   targetUser.ID,
	}, currentUser.ID)
	if err != nil {
		return nil, mapSpaceMutationError(err, "failed to create space handover")
	}
	s.createSpaceHandoverNotification(ctx, space, currentUser, targetUser, created)
	s.SSEHub.publishSpaceChanged()
	return convertSpaceHandoverFromStore(space, currentUser, targetUser, created), nil
}

// GetSpaceHandover gets one handover for a party or a Space administrator.
func (s *APIService) GetSpaceHandover(ctx context.Context, request *apipb.GetSpaceHandoverRequest) (*apipb.SpaceHandover, error) {
	currentUser, err := s.requireCurrentSpaceUser(ctx)
	if err != nil {
		return nil, err
	}
	space, handover, _, err := s.resolveSpaceHandoverResource(ctx, request.Name, currentUser)
	if err != nil {
		return nil, err
	}
	usersByID := s.loadHandoverPartyUsers(ctx, []*store.SpaceHandover{handover})
	return convertSpaceHandoverFromStore(space, usersByID[handover.FromUserID], usersByID[handover.ToUserID], handover), nil
}

// ListSpaceHandovers lists a Space's handovers for its administrators.
func (s *APIService) ListSpaceHandovers(ctx context.Context, request *apipb.ListSpaceHandoversRequest) (*apipb.ListSpaceHandoversResponse, error) {
	currentUser, err := s.requireCurrentSpaceUser(ctx)
	if err != nil {
		return nil, err
	}
	space, callerMembership, err := s.resolveMemberSpace(ctx, request.Parent, currentUser)
	if err != nil {
		return nil, err
	}
	if err := requireSpaceAdministrator(callerMembership); err != nil {
		return nil, err
	}
	limit, offset, err := listSpacePage(request.PageSize, request.PageToken)
	if err != nil {
		return nil, err
	}
	limitPlusOne := limit + 1
	handovers, err := s.Store.ListSpaceHandovers(ctx, &store.FindSpaceHandover{
		SpaceID: &space.ID,
		Limit:   &limitPlusOne,
		Offset:  &offset,
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to list space handovers: %v", err)
	}
	nextPageToken := ""
	if len(handovers) == limitPlusOne {
		handovers = handovers[:limit]
		nextPageToken, err = getPageToken(limit, offset+limit)
		if err != nil {
			return nil, err
		}
	}
	usersByID := s.loadHandoverPartyUsers(ctx, handovers)
	response := &apipb.ListSpaceHandoversResponse{SpaceHandovers: make([]*apipb.SpaceHandover, 0, len(handovers)), NextPageToken: nextPageToken}
	for _, handover := range handovers {
		response.SpaceHandovers = append(response.SpaceHandovers, convertSpaceHandoverFromStore(
			space, usersByID[handover.FromUserID], usersByID[handover.ToUserID], handover))
	}
	return response, nil
}

// ListUserSpaceHandovers lists the authenticated user's received handovers.
func (s *APIService) ListUserSpaceHandovers(ctx context.Context, request *apipb.ListUserSpaceHandoversRequest) (*apipb.ListUserSpaceHandoversResponse, error) {
	currentUser, err := s.requireCurrentSpaceUser(ctx)
	if err != nil {
		return nil, err
	}
	username, err := parseUsernameFromName(request.Parent)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid user parent: %v", err)
	}
	if username != currentUser.Username {
		return nil, status.Error(codes.PermissionDenied, "users may only list their own space handovers")
	}
	limit, offset, err := listSpacePage(request.PageSize, request.PageToken)
	if err != nil {
		return nil, err
	}
	limitPlusOne := limit + 1
	handovers, err := s.Store.ListSpaceHandovers(ctx, &store.FindSpaceHandover{
		ToUserID: &currentUser.ID,
		Limit:    &limitPlusOne,
		Offset:   &offset,
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to list user space handovers: %v", err)
	}
	nextPageToken := ""
	if len(handovers) == limitPlusOne {
		handovers = handovers[:limit]
		nextPageToken, err = getPageToken(limit, offset+limit)
		if err != nil {
			return nil, err
		}
	}
	spaceIDs := make([]int32, 0, len(handovers))
	for _, handover := range handovers {
		spaceIDs = append(spaceIDs, handover.SpaceID)
	}
	spaces, err := s.Store.ListSpaces(ctx, &store.FindSpace{IDList: spaceIDs})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to resolve handover spaces: %v", err)
	}
	spacesByID := make(map[int32]*store.Space, len(spaces))
	for _, space := range spaces {
		spacesByID[space.ID] = space
	}
	usersByID := s.loadHandoverPartyUsers(ctx, handovers)
	response := &apipb.ListUserSpaceHandoversResponse{SpaceHandovers: make([]*apipb.SpaceHandover, 0, len(handovers)), NextPageToken: nextPageToken}
	for _, handover := range handovers {
		response.SpaceHandovers = append(response.SpaceHandovers, convertSpaceHandoverFromStore(
			spacesByID[handover.SpaceID], usersByID[handover.FromUserID], usersByID[handover.ToUserID], handover))
	}
	return response, nil
}

// AcceptSpaceHandover is the successor's consent in their own session. The
// store transaction performs the atomic role swap and keeps an admin at all
// times.
func (s *APIService) AcceptSpaceHandover(ctx context.Context, request *apipb.AcceptSpaceHandoverRequest) (*apipb.SpaceMember, error) {
	currentUser, err := s.requireCurrentSpaceUser(ctx)
	if err != nil {
		return nil, err
	}
	space, handover, _, err := s.resolveSpaceHandoverResource(ctx, request.Name, currentUser)
	if err != nil {
		return nil, err
	}
	if handover.ToUserID != currentUser.ID {
		return nil, status.Error(codes.PermissionDenied, "only the named successor may accept a space handover")
	}
	updated, member, err := s.Store.AcceptSpaceHandover(ctx, &store.AcceptSpaceHandover{ID: handover.ID, ActorUserID: currentUser.ID})
	if err != nil {
		return nil, mapSpaceMutationError(err, "failed to accept space handover")
	}
	fromUser, err := s.Store.GetUser(ctx, &store.FindUser{ID: &handover.FromUserID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to resolve outgoing admin: %v", err)
	}
	if fromUser != nil {
		s.createSpaceHandoverResultNotification(ctx, space, updated, fromUser, currentUser)
	}
	s.SSEHub.publishSpaceChanged()
	return convertSpaceMemberFromStore(space, currentUser, member), nil
}

// RejectSpaceHandover is the successor's decline; no role changes.
func (s *APIService) RejectSpaceHandover(ctx context.Context, request *apipb.RejectSpaceHandoverRequest) (*emptypb.Empty, error) {
	currentUser, err := s.requireCurrentSpaceUser(ctx)
	if err != nil {
		return nil, err
	}
	space, handover, _, err := s.resolveSpaceHandoverResource(ctx, request.Name, currentUser)
	if err != nil {
		return nil, err
	}
	if handover.ToUserID != currentUser.ID {
		return nil, status.Error(codes.PermissionDenied, "only the named successor may reject a space handover")
	}
	updated, err := s.Store.RejectSpaceHandover(ctx, &store.RejectSpaceHandover{ID: handover.ID, ActorUserID: currentUser.ID})
	if err != nil {
		return nil, mapSpaceMutationError(err, "failed to reject space handover")
	}
	fromUser, err := s.Store.GetUser(ctx, &store.FindUser{ID: &handover.FromUserID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to resolve outgoing admin: %v", err)
	}
	if fromUser != nil {
		s.createSpaceHandoverResultNotification(ctx, space, updated, fromUser, currentUser)
	}
	s.SSEHub.publishSpaceChanged()
	return &emptypb.Empty{}, nil
}

// CancelSpaceHandover cancels a pending request. Only a Space administrator
// can cancel; the outgoing admin's role is untouched.
func (s *APIService) CancelSpaceHandover(ctx context.Context, request *apipb.CancelSpaceHandoverRequest) (*apipb.SpaceHandover, error) {
	currentUser, err := s.requireCurrentSpaceUser(ctx)
	if err != nil {
		return nil, err
	}
	space, handover, callerMembership, err := s.resolveSpaceHandoverResource(ctx, request.Name, currentUser)
	if err != nil {
		return nil, err
	}
	if err := requireSpaceAdministrator(callerMembership); err != nil {
		return nil, err
	}
	updated, err := s.Store.CancelSpaceHandover(ctx, &store.CancelSpaceHandover{ID: handover.ID, ActorUserID: currentUser.ID})
	if err != nil {
		return nil, mapSpaceMutationError(err, "failed to cancel space handover")
	}
	usersByID := s.loadHandoverPartyUsers(ctx, []*store.SpaceHandover{updated})
	s.SSEHub.publishSpaceChanged()
	return convertSpaceHandoverFromStore(space, usersByID[updated.FromUserID], usersByID[updated.ToUserID], updated), nil
}
