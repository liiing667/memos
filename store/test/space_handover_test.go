package test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/usememos/memos/store"
)

// handoverFixture creates a Space with an ADMIN owner and a USER member and
// returns the three users/space needed by handover tests.
func handoverFixture(t *testing.T, ctx context.Context, ts *store.Store, prefix string) (owner, member *store.User, space *store.Space) {
	t.Helper()
	owner, err := ts.CreateUser(ctx, &store.User{Username: prefix + "-owner", Role: store.RoleUser, PasswordHash: "hash"})
	require.NoError(t, err)
	member, err = ts.CreateUser(ctx, &store.User{Username: prefix + "-member", Role: store.RoleUser, PasswordHash: "hash"})
	require.NoError(t, err)
	space, err = ts.CreateSpace(ctx, &store.Space{UID: prefix + "-space", Title: prefix + " Space"}, owner.ID)
	require.NoError(t, err)
	_, err = createSpaceMemberForTest(ctx, ts, &store.SpaceMember{SpaceID: space.ID, UserID: member.ID, Role: store.SpaceMemberRoleUser}, owner.ID)
	require.NoError(t, err)
	return owner, member, space
}

func TestSpaceHandoverStoreAcceptSwapsRolesAtomically(t *testing.T) {
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()
	owner, member, space := handoverFixture(t, ctx, ts, "ho-accept")

	handover, err := ts.CreateSpaceHandover(ctx, &store.CreateSpaceHandover{
		UID:        "ho-accept-uid-1",
		SpaceID:    space.ID,
		FromUserID: owner.ID,
		ToUserID:   member.ID,
	}, owner.ID)
	require.NoError(t, err)
	require.Equal(t, store.SpaceHandoverStatusPending, handover.Status)

	// At most one pending handover per Space.
	_, err = ts.CreateSpaceHandover(ctx, &store.CreateSpaceHandover{
		UID:        "ho-accept-uid-2",
		SpaceID:    space.ID,
		FromUserID: owner.ID,
		ToUserID:   member.ID,
	}, owner.ID)
	require.ErrorIs(t, err, store.ErrSpaceHandoverAlreadyPending)

	// Only the named successor can accept.
	_, _, err = ts.AcceptSpaceHandover(ctx, &store.AcceptSpaceHandover{ID: handover.ID, ActorUserID: owner.ID})
	require.ErrorIs(t, err, store.ErrSpacePermissionDenied)

	accepted, newMember, err := ts.AcceptSpaceHandover(ctx, &store.AcceptSpaceHandover{ID: handover.ID, ActorUserID: member.ID})
	require.NoError(t, err)
	require.Equal(t, store.SpaceHandoverStatusAccepted, accepted.Status)
	require.NotZero(t, accepted.ResolvedTs)
	require.Equal(t, store.SpaceMemberRoleAdmin, newMember.Role)

	ownerMembership, err := ts.GetSpaceMember(ctx, &store.FindSpaceMember{SpaceID: &space.ID, UserID: &owner.ID})
	require.NoError(t, err)
	require.Equal(t, store.SpaceMemberRoleUser, ownerMembership.Role)
	memberMembership, err := ts.GetSpaceMember(ctx, &store.FindSpaceMember{SpaceID: &space.ID, UserID: &member.ID})
	require.NoError(t, err)
	require.Equal(t, store.SpaceMemberRoleAdmin, memberMembership.Role)

	// Exactly one active admin remains after the swap.
	admins, err := ts.ListSpaceMembers(ctx, &store.FindSpaceMember{SpaceID: &space.ID})
	require.NoError(t, err)
	adminCount := 0
	for _, m := range admins {
		if m.Role == store.SpaceMemberRoleAdmin {
			adminCount++
		}
	}
	require.Equal(t, 1, adminCount)

	// A second accept on the resolved handover fails.
	_, _, err = ts.AcceptSpaceHandover(ctx, &store.AcceptSpaceHandover{ID: handover.ID, ActorUserID: member.ID})
	require.ErrorIs(t, err, store.ErrSpaceHandoverNotPending)

	// The terminal record releases the pending slot: the new admin (member)
	// can open a handover back to the now-regular owner.
	second, err := ts.CreateSpaceHandover(ctx, &store.CreateSpaceHandover{
		UID:        "ho-accept-uid-3",
		SpaceID:    space.ID,
		FromUserID: member.ID,
		ToUserID:   owner.ID,
	}, member.ID)
	require.NoError(t, err)
	cancelled, err := ts.CancelSpaceHandover(ctx, &store.CancelSpaceHandover{ID: second.ID, ActorUserID: member.ID})
	require.NoError(t, err)
	require.Equal(t, store.SpaceHandoverStatusCancelled, cancelled.Status)
}

func TestSpaceHandoverStoreRejectAndCancel(t *testing.T) {
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()
	owner, member, space := handoverFixture(t, ctx, ts, "ho-rc-store")

	rejected, err := ts.CreateSpaceHandover(ctx, &store.CreateSpaceHandover{
		UID:        "ho-rc-uid-1",
		SpaceID:    space.ID,
		FromUserID: owner.ID,
		ToUserID:   member.ID,
	}, owner.ID)
	require.NoError(t, err)
	rejectedRecord, err := ts.RejectSpaceHandover(ctx, &store.RejectSpaceHandover{ID: rejected.ID, ActorUserID: member.ID})
	require.NoError(t, err)
	require.Equal(t, store.SpaceHandoverStatusRejected, rejectedRecord.Status)

	// Roles are untouched by rejection.
	ownerMembership, err := ts.GetSpaceMember(ctx, &store.FindSpaceMember{SpaceID: &space.ID, UserID: &owner.ID})
	require.NoError(t, err)
	require.Equal(t, store.SpaceMemberRoleAdmin, ownerMembership.Role)

	cancelled, err := ts.CreateSpaceHandover(ctx, &store.CreateSpaceHandover{
		UID:        "ho-rc-uid-2",
		SpaceID:    space.ID,
		FromUserID: owner.ID,
		ToUserID:   member.ID,
	}, owner.ID)
	require.NoError(t, err)
	// A regular member cannot cancel.
	_, err = ts.CancelSpaceHandover(ctx, &store.CancelSpaceHandover{ID: cancelled.ID, ActorUserID: member.ID})
	require.ErrorIs(t, err, store.ErrSpacePermissionDenied)
	cancelledRecord, err := ts.CancelSpaceHandover(ctx, &store.CancelSpaceHandover{ID: cancelled.ID, ActorUserID: owner.ID})
	require.NoError(t, err)
	require.Equal(t, store.SpaceHandoverStatusCancelled, cancelledRecord.Status)

	// The successor cannot reject an already cancelled handover.
	_, err = ts.RejectSpaceHandover(ctx, &store.RejectSpaceHandover{ID: cancelled.ID, ActorUserID: member.ID})
	require.ErrorIs(t, err, store.ErrSpaceHandoverNotPending)
}

func TestSpaceHandoverStoreRejectsTargetOutsideSpace(t *testing.T) {
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()
	owner, _, space := handoverFixture(t, ctx, ts, "ho-cross")
	otherOwner, err := ts.CreateUser(ctx, &store.User{Username: "ho-cross-other-owner", Role: store.RoleUser, PasswordHash: "hash"})
	require.NoError(t, err)
	otherSpace, err := ts.CreateSpace(ctx, &store.Space{UID: "ho-cross-other-space", Title: "Other"}, otherOwner.ID)
	require.NoError(t, err)
	_ = otherSpace

	// The target is an administrator of another Space and has no membership in
	// this Space; the driver must reject the handover.
	_, err = ts.CreateSpaceHandover(ctx, &store.CreateSpaceHandover{
		UID:        "ho-cross-uid-1",
		SpaceID:    space.ID,
		FromUserID: owner.ID,
		ToUserID:   otherOwner.ID,
	}, owner.ID)
	require.ErrorIs(t, err, store.ErrSpaceHandoverTargetInvalid)
}

func TestSpaceHandoverSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	dsn := filepath.Join(t.TempDir(), "handover-restart.db")
	first := NewTestingStoreWithDSN(ctx, t, "sqlite", dsn)
	require.NoError(t, first.Migrate(ctx))
	owner, member, space := handoverFixture(t, ctx, first, "ho-restart")
	handover, err := first.CreateSpaceHandover(ctx, &store.CreateSpaceHandover{
		UID:        "ho-restart-uid-1",
		SpaceID:    space.ID,
		FromUserID: owner.ID,
		ToUserID:   member.ID,
	}, owner.ID)
	require.NoError(t, err)
	require.NoError(t, first.Close())

	// Reopen the same database file, as a service restart would.
	second := NewTestingStoreWithDSN(ctx, t, "sqlite", dsn)
	require.NoError(t, second.Migrate(ctx))
	defer second.Close()
	reloaded, err := second.GetSpaceHandover(ctx, &store.FindSpaceHandover{UID: &handover.UID})
	require.NoError(t, err)
	require.NotNil(t, reloaded)
	require.Equal(t, store.SpaceHandoverStatusPending, reloaded.Status)

	accepted, newMember, err := second.AcceptSpaceHandover(ctx, &store.AcceptSpaceHandover{ID: reloaded.ID, ActorUserID: member.ID})
	require.NoError(t, err)
	require.Equal(t, store.SpaceHandoverStatusAccepted, accepted.Status)
	require.Equal(t, store.SpaceMemberRoleAdmin, newMember.Role)
}
