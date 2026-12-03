package access

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/usememos/memos/store"
)

func TestCanManageSpaceMemo(t *testing.T) {
	author := &store.User{ID: 1, RowStatus: store.Normal, Role: store.RoleUser}
	spaceAdmin := &store.User{ID: 2, RowStatus: store.Normal, Role: store.RoleUser}
	plainMember := &store.User{ID: 3, RowStatus: store.Normal, Role: store.RoleUser}
	outsider := &store.User{ID: 4, RowStatus: store.Normal, Role: store.RoleUser}
	instanceAdmin := &store.User{ID: 5, RowStatus: store.Normal, Role: store.RoleAdmin}
	archivedAdmin := &store.User{ID: 6, RowStatus: store.Archived, Role: store.RoleUser}

	spaceID := int32(7)
	otherSpaceID := int32(8)
	memo := &store.Memo{ID: 10, CreatorID: author.ID, RowStatus: store.Normal, Visibility: store.SpaceAudience, SpaceID: &spaceID}

	adminMembership := &store.SpaceMember{SpaceID: spaceID, UserID: spaceAdmin.ID, Role: store.SpaceMemberRoleAdmin}
	userMembership := &store.SpaceMember{SpaceID: spaceID, UserID: plainMember.ID, Role: store.SpaceMemberRoleUser}
	otherSpaceMembership := &store.SpaceMember{SpaceID: otherSpaceID, UserID: spaceAdmin.ID, Role: store.SpaceMemberRoleAdmin}
	invitedMembership := &store.SpaceMember{SpaceID: spaceID, UserID: archivedAdmin.ID, Role: store.SpaceMemberRoleAdmin}

	require.True(t, CanManageSpaceMemo(author, memo, nil), "the author always manages their memo")
	require.True(t, CanManageSpaceMemo(instanceAdmin, memo, nil), "an instance admin is the superuser")
	require.True(t, CanManageSpaceMemo(spaceAdmin, memo, adminMembership), "a Space admin manages memos placed in their Space")
	require.False(t, CanManageSpaceMemo(plainMember, memo, userMembership), "a plain member cannot edit another member's memo")
	require.False(t, CanManageSpaceMemo(outsider, memo, nil), "a non-member cannot edit")
	require.False(t, CanManageSpaceMemo(spaceAdmin, memo, otherSpaceMembership), "Space admin authority does not cross Spaces")
	require.False(t, CanManageSpaceMemo(archivedAdmin, memo, invitedMembership), "an inactive actor keeps no authority")

	unassigned := *memo
	unassigned.SpaceID = nil
	require.False(t, CanManageSpaceMemo(spaceAdmin, &unassigned, adminMembership), "a Space admin has no authority over unassigned memos")
}
