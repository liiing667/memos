package api

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/store"
)

func handoverMemberRole(t *testing.T, service *APIService, viewer *store.User, spaceName, username string) apipb.SpaceMember_Role {
	t.Helper()
	members, err := service.ListSpaceMembers(userCtx(context.Background(), viewer.ID), &apipb.ListSpaceMembersRequest{Parent: spaceName, PageSize: 1000})
	require.NoError(t, err)
	want := BuildUserName(username)
	for _, member := range members.SpaceMembers {
		if member.User == want {
			return member.Role
		}
	}
	t.Fatalf("member %s not found", username)
	return apipb.SpaceMember_ROLE_UNSPECIFIED
}

func handoverNotificationState(t *testing.T, service *APIService, user *store.User, handoverName string) apipb.SpaceHandover_Status {
	t.Helper()
	resp, err := service.ListUserNotifications(userCtx(context.Background(), user.ID), &apipb.ListUserNotificationsRequest{Parent: BuildUserName(user.Username)})
	require.NoError(t, err)
	for _, notification := range resp.Notifications {
		payload := notification.GetSpaceHandover()
		if payload != nil && payload.SpaceHandover == handoverName {
			return payload.State
		}
	}
	return apipb.SpaceHandover_STATUS_UNSPECIFIED
}

// TestSpaceHandoverTransferLifecycle runs the complete handover from the
// administrator's window and the successor's separate session, and checks the
// members page, permission checks and both inboxes agree on the result.
func TestSpaceHandoverTransferLifecycle(t *testing.T) {
	ctx := context.Background()
	service := newIntegrationService(t)

	owner := createSpaceTestUser(ctx, t, service, "handover-owner", store.RoleUser)
	successor := createSpaceTestUser(ctx, t, service, "handover-successor", store.RoleUser)
	space, err := service.CreateSpace(userCtx(ctx, owner.ID), &apipb.CreateSpaceRequest{Space: &apipb.Space{Title: "Handover Lifecycle"}})
	require.NoError(t, err)
	inviteAndAcceptSpaceTestUser(ctx, t, service, owner, successor, space, apipb.SpaceMember_USER)

	handover, err := service.CreateSpaceHandover(userCtx(ctx, owner.ID), &apipb.CreateSpaceHandoverRequest{
		Parent:        space.Name,
		SpaceHandover: &apipb.SpaceHandover{ToUser: BuildUserName(successor.Username)},
	})
	require.NoError(t, err)
	require.Equal(t, apipb.SpaceHandover_PENDING, handover.Status)
	require.Equal(t, space.Name, handover.Space)
	require.Equal(t, BuildUserName(owner.Username), handover.FromUser)
	require.Equal(t, BuildUserName(successor.Username), handover.ToUser)
	require.NotEmpty(t, handover.Name)

	// The successor sees the pending request in their own received list.
	received, err := service.ListUserSpaceHandovers(userCtx(ctx, successor.ID), &apipb.ListUserSpaceHandoversRequest{Parent: BuildUserName(successor.Username)})
	require.NoError(t, err)
	require.Len(t, received.SpaceHandovers, 1)
	require.Equal(t, handover.Name, received.SpaceHandovers[0].Name)

	// The successor accepts from their session ("another window").
	member, err := service.AcceptSpaceHandover(userCtx(ctx, successor.ID), &apipb.AcceptSpaceHandoverRequest{Name: handover.Name})
	require.NoError(t, err)
	require.Equal(t, apipb.SpaceMember_ADMIN, member.Role)

	require.Equal(t, apipb.SpaceMember_ADMIN, handoverMemberRole(t, service, owner, space.Name, successor.Username))
	require.Equal(t, apipb.SpaceMember_USER, handoverMemberRole(t, service, owner, space.Name, owner.Username))

	resolved, err := service.GetSpaceHandover(userCtx(ctx, owner.ID), &apipb.GetSpaceHandoverRequest{Name: handover.Name})
	require.NoError(t, err)
	require.Equal(t, apipb.SpaceHandover_ACCEPTED, resolved.Status)
	require.NotNil(t, resolved.ResolveTime)

	// Permission checks follow the new roles.
	_, err = service.UpdateSpace(userCtx(ctx, owner.ID), &apipb.UpdateSpaceRequest{
		Space:      &apipb.Space{Name: space.Name, Title: "owner cannot rename"},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"title"}},
	})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = service.UpdateSpace(userCtx(ctx, successor.ID), &apipb.UpdateSpaceRequest{
		Space:      &apipb.Space{Name: space.Name, Title: "successor renames"},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"title"}},
	})
	require.NoError(t, err)

	// Inbox consistency for both parties.
	require.Equal(t, apipb.SpaceHandover_ACCEPTED, handoverNotificationState(t, service, successor, handover.Name))
	require.Equal(t, apipb.SpaceHandover_ACCEPTED, handoverNotificationState(t, service, owner, handover.Name))
}

// TestSpaceHandoverAuthorizationAndCrossSpace guards the privilege boundary:
// ordinary members cannot open handovers, a target outside the Space is
// rejected, and only the named successor can accept.
func TestSpaceHandoverAuthorizationAndCrossSpace(t *testing.T) {
	ctx := context.Background()
	service := newIntegrationService(t)

	owner := createSpaceTestUser(ctx, t, service, "ho-auth-owner", store.RoleUser)
	member := createSpaceTestUser(ctx, t, service, "ho-auth-member", store.RoleUser)
	outsider := createSpaceTestUser(ctx, t, service, "ho-auth-outsider", store.RoleUser)
	space, err := service.CreateSpace(userCtx(ctx, owner.ID), &apipb.CreateSpaceRequest{Space: &apipb.Space{Title: "Auth Space"}})
	require.NoError(t, err)
	inviteAndAcceptSpaceTestUser(ctx, t, service, owner, member, space, apipb.SpaceMember_USER)

	otherSpace, err := service.CreateSpace(userCtx(ctx, outsider.ID), &apipb.CreateSpaceRequest{Space: &apipb.Space{Title: "Other Space"}})
	require.NoError(t, err)
	_ = otherSpace

	// A regular member cannot open a handover.
	_, err = service.CreateSpaceHandover(userCtx(ctx, member.ID), &apipb.CreateSpaceHandoverRequest{
		Parent:        space.Name,
		SpaceHandover: &apipb.SpaceHandover{ToUser: BuildUserName(outsider.Username)},
	})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	// The outsider is an administrator of another Space but not a member of
	// this one; targeting them must not escalate across the Space boundary.
	_, err = service.CreateSpaceHandover(userCtx(ctx, owner.ID), &apipb.CreateSpaceHandoverRequest{
		Parent:        space.Name,
		SpaceHandover: &apipb.SpaceHandover{ToUser: BuildUserName(outsider.Username)},
	})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))

	// An unknown target user is a not-found.
	_, err = service.CreateSpaceHandover(userCtx(ctx, owner.ID), &apipb.CreateSpaceHandoverRequest{
		Parent:        space.Name,
		SpaceHandover: &apipb.SpaceHandover{ToUser: BuildUserName("ghost-user")},
	})
	require.Equal(t, codes.NotFound, status.Code(err))

	handover, err := service.CreateSpaceHandover(userCtx(ctx, owner.ID), &apipb.CreateSpaceHandoverRequest{
		Parent:        space.Name,
		SpaceHandover: &apipb.SpaceHandover{ToUser: BuildUserName(member.Username)},
	})
	require.NoError(t, err)

	// The outgoing administrator cannot accept on the successor's behalf.
	_, err = service.AcceptSpaceHandover(userCtx(ctx, owner.ID), &apipb.AcceptSpaceHandoverRequest{Name: handover.Name})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	// The successor cannot cancel; only a Space administrator can.
	_, err = service.CancelSpaceHandover(userCtx(ctx, member.ID), &apipb.CancelSpaceHandoverRequest{Name: handover.Name})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	// A non-party member cannot read the handover (reported as not found).
	bystander := createSpaceTestUser(ctx, t, service, "ho-auth-bystander", store.RoleUser)
	inviteAndAcceptSpaceTestUser(ctx, t, service, owner, bystander, space, apipb.SpaceMember_USER)
	_, err = service.GetSpaceHandover(userCtx(ctx, bystander.ID), &apipb.GetSpaceHandoverRequest{Name: handover.Name})
	require.Equal(t, codes.NotFound, status.Code(err))
}

// TestSpaceHandoverRejectAndCancel verifies terminal states leave the admin
// in place, update the inbox state, and release the one-pending-handover slot.
func TestSpaceHandoverRejectAndCancel(t *testing.T) {
	ctx := context.Background()
	service := newIntegrationService(t)

	owner := createSpaceTestUser(ctx, t, service, "ho-rc-owner", store.RoleUser)
	successor := createSpaceTestUser(ctx, t, service, "ho-rc-successor", store.RoleUser)
	space, err := service.CreateSpace(userCtx(ctx, owner.ID), &apipb.CreateSpaceRequest{Space: &apipb.Space{Title: "Reject Cancel Space"}})
	require.NoError(t, err)
	inviteAndAcceptSpaceTestUser(ctx, t, service, owner, successor, space, apipb.SpaceMember_USER)

	rejected, err := service.CreateSpaceHandover(userCtx(ctx, owner.ID), &apipb.CreateSpaceHandoverRequest{
		Parent:        space.Name,
		SpaceHandover: &apipb.SpaceHandover{ToUser: BuildUserName(successor.Username)},
	})
	require.NoError(t, err)
	_, err = service.RejectSpaceHandover(userCtx(ctx, successor.ID), &apipb.RejectSpaceHandoverRequest{Name: rejected.Name})
	require.NoError(t, err)

	state, err := service.GetSpaceHandover(userCtx(ctx, owner.ID), &apipb.GetSpaceHandoverRequest{Name: rejected.Name})
	require.NoError(t, err)
	require.Equal(t, apipb.SpaceHandover_REJECTED, state.Status)
	require.Equal(t, apipb.SpaceMember_ADMIN, handoverMemberRole(t, service, owner, space.Name, owner.Username))
	require.Equal(t, apipb.SpaceMember_USER, handoverMemberRole(t, service, owner, space.Name, successor.Username))
	require.Equal(t, apipb.SpaceHandover_REJECTED, handoverNotificationState(t, service, successor, rejected.Name))

	// A terminal handover releases the unique pending slot.
	cancelled, err := service.CreateSpaceHandover(userCtx(ctx, owner.ID), &apipb.CreateSpaceHandoverRequest{
		Parent:        space.Name,
		SpaceHandover: &apipb.SpaceHandover{ToUser: BuildUserName(successor.Username)},
	})
	require.NoError(t, err)
	_, err = service.CancelSpaceHandover(userCtx(ctx, owner.ID), &apipb.CancelSpaceHandoverRequest{Name: cancelled.Name})
	require.NoError(t, err)
	state, err = service.GetSpaceHandover(userCtx(ctx, owner.ID), &apipb.GetSpaceHandoverRequest{Name: cancelled.Name})
	require.NoError(t, err)
	require.Equal(t, apipb.SpaceHandover_CANCELLED, state.Status)
	require.Equal(t, apipb.SpaceHandover_CANCELLED, handoverNotificationState(t, service, successor, cancelled.Name))

	// Resolving an already terminal handover fails closed.
	_, err = service.RejectSpaceHandover(userCtx(ctx, successor.ID), &apipb.RejectSpaceHandoverRequest{Name: cancelled.Name})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
}

// TestSpaceHandoverConcurrentResolution races accept and reject for one
// pending handover. Exactly one transition wins and the Space always keeps
// an administrator with roles matching the winning outcome.
func TestSpaceHandoverConcurrentResolution(t *testing.T) {
	ctx := context.Background()
	service := newIntegrationService(t)

	owner := createSpaceTestUser(ctx, t, service, "ho-race-owner", store.RoleUser)
	successor := createSpaceTestUser(ctx, t, service, "ho-race-successor", store.RoleUser)
	space, err := service.CreateSpace(userCtx(ctx, owner.ID), &apipb.CreateSpaceRequest{Space: &apipb.Space{Title: "Race Space"}})
	require.NoError(t, err)
	inviteAndAcceptSpaceTestUser(ctx, t, service, owner, successor, space, apipb.SpaceMember_USER)

	handover, err := service.CreateSpaceHandover(userCtx(ctx, owner.ID), &apipb.CreateSpaceHandoverRequest{
		Parent:        space.Name,
		SpaceHandover: &apipb.SpaceHandover{ToUser: BuildUserName(successor.Username)},
	})
	require.NoError(t, err)

	const goroutines = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(accept bool) {
			defer wg.Done()
			var callErr error
			if accept {
				_, callErr = service.AcceptSpaceHandover(userCtx(ctx, successor.ID), &apipb.AcceptSpaceHandoverRequest{Name: handover.Name})
			} else {
				_, callErr = service.RejectSpaceHandover(userCtx(ctx, successor.ID), &apipb.RejectSpaceHandoverRequest{Name: handover.Name})
			}
			mu.Lock()
			if callErr == nil {
				wins++
			}
			mu.Unlock()
		}(i%2 == 0)
	}
	wg.Wait()
	require.Equal(t, 1, wins, "exactly one concurrent transition must succeed")

	final, err := service.GetSpaceHandover(userCtx(ctx, owner.ID), &apipb.GetSpaceHandoverRequest{Name: handover.Name})
	require.NoError(t, err)
	require.True(t, final.Status == apipb.SpaceHandover_ACCEPTED || final.Status == apipb.SpaceHandover_REJECTED)

	admins := 0
	members, err := service.ListSpaceMembers(userCtx(ctx, owner.ID), &apipb.ListSpaceMembersRequest{Parent: space.Name, PageSize: 1000})
	require.NoError(t, err)
	for _, member := range members.SpaceMembers {
		if member.Role == apipb.SpaceMember_ADMIN {
			admins++
		}
	}
	require.GreaterOrEqual(t, admins, 1, "a Space must always retain an administrator")
	if final.Status == apipb.SpaceHandover_ACCEPTED {
		require.Equal(t, apipb.SpaceMember_ADMIN, handoverMemberRole(t, service, owner, space.Name, successor.Username))
		require.Equal(t, apipb.SpaceMember_USER, handoverMemberRole(t, service, owner, space.Name, owner.Username))
	} else {
		require.Equal(t, apipb.SpaceMember_ADMIN, handoverMemberRole(t, service, owner, space.Name, owner.Username))
		require.Equal(t, apipb.SpaceMember_USER, handoverMemberRole(t, service, owner, space.Name, successor.Username))
	}
}
