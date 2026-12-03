package test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/store"
)

// TestSpaceAdminEditsMemberMemoWithinSpace verifies that a Space admin can
// edit memos placed in their Space while ordinary members and non-members
// cannot, and that the authority never crosses the Space boundary.
func TestSpaceAdminEditsMemberMemoWithinSpace(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	author, err := ts.CreateRegularUser(ctx, "space-memo-author")
	require.NoError(t, err)
	spaceAdmin, err := ts.CreateRegularUser(ctx, "space-memo-admin")
	require.NoError(t, err)
	plainMember, err := ts.CreateRegularUser(ctx, "space-memo-member")
	require.NoError(t, err)
	outsider, err := ts.CreateRegularUser(ctx, "space-memo-outsider")
	require.NoError(t, err)
	authorCtx := ts.CreateUserContext(ctx, author.ID)
	adminCtx := ts.CreateUserContext(ctx, spaceAdmin.ID)
	memberCtx := ts.CreateUserContext(ctx, plainMember.ID)
	outsiderCtx := ts.CreateUserContext(ctx, outsider.ID)

	space, err := ts.Store.CreateSpace(ctx, &store.Space{UID: "managed-space", Title: "Managed"}, author.ID)
	require.NoError(t, err)
	for _, member := range []*store.SpaceMember{
		{SpaceID: space.ID, UserID: spaceAdmin.ID, Role: store.SpaceMemberRoleAdmin},
		{SpaceID: space.ID, UserID: plainMember.ID, Role: store.SpaceMemberRoleUser},
	} {
		_, err := ts.InviteAndAcceptSpaceMember(ctx, member, author.ID)
		require.NoError(t, err)
	}
	spaceName := "spaces/" + space.UID

	spaceMemo, err := ts.Service.CreateMemo(authorCtx, &apipb.CreateMemoRequest{Memo: &apipb.Memo{
		Content: "team memo", Visibility: apipb.Visibility_SPACE, Space: &spaceName,
	}})
	require.NoError(t, err)
	require.NotNil(t, spaceMemo.Revision)
	require.EqualValues(t, 0, spaceMemo.GetRevision())

	privateMemo, err := ts.Service.CreateMemo(authorCtx, &apipb.CreateMemoRequest{Memo: &apipb.Memo{
		Content: "author private", Visibility: apipb.Visibility_PRIVATE,
	}})
	require.NoError(t, err)

	// A plain member can read but not edit another member's Space memo.
	readable, err := ts.Service.GetMemo(memberCtx, &apipb.GetMemoRequest{Name: spaceMemo.Name})
	require.NoError(t, err)
	require.Equal(t, "team memo", readable.Content)
	_, err = ts.Service.UpdateMemo(memberCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: spaceMemo.Name, Content: "member edit"},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"content"}},
	})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	// Non-members see nothing and cannot edit.
	_, err = ts.Service.GetMemo(outsiderCtx, &apipb.GetMemoRequest{Name: spaceMemo.Name})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = ts.Service.UpdateMemo(outsiderCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: spaceMemo.Name, Content: "outsider edit"},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"content"}},
	})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	// The Space admin edits the memo; authorship stays with the creator.
	edited, err := ts.Service.UpdateMemo(adminCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: spaceMemo.Name, Content: "admin edit"},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"content"}},
	})
	require.NoError(t, err)
	require.Equal(t, "admin edit", edited.Content)
	require.Equal(t, "users/"+author.Username, edited.Creator)
	require.EqualValues(t, 1, edited.GetRevision(), "every committed edit advances the shared revision")

	// Space admin authority never reaches memos outside the Space.
	_, err = ts.Service.UpdateMemo(adminCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: privateMemo.Name, Content: "cross-boundary edit"},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"content"}},
	})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

// TestSpaceAdminRevisionConflictIsRecoverable verifies optimistic
// concurrency: a stale revision is refused without touching the stored body,
// and the error carries the current revision for recovery.
func TestSpaceAdminRevisionConflictIsRecoverable(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	author, err := ts.CreateRegularUser(ctx, "conflict-author")
	require.NoError(t, err)
	spaceAdmin, err := ts.CreateRegularUser(ctx, "conflict-admin")
	require.NoError(t, err)
	authorCtx := ts.CreateUserContext(ctx, author.ID)
	adminCtx := ts.CreateUserContext(ctx, spaceAdmin.ID)

	space, err := ts.Store.CreateSpace(ctx, &store.Space{UID: "conflict-space", Title: "Conflict"}, author.ID)
	require.NoError(t, err)
	_, err = ts.InviteAndAcceptSpaceMember(ctx, &store.SpaceMember{
		SpaceID: space.ID, UserID: spaceAdmin.ID, Role: store.SpaceMemberRoleAdmin,
	}, author.ID)
	require.NoError(t, err)
	spaceName := "spaces/" + space.UID

	memo, err := ts.Service.CreateMemo(authorCtx, &apipb.CreateMemoRequest{Memo: &apipb.Memo{
		Content: "v0 body", Visibility: apipb.Visibility_SPACE, Space: &spaceName,
	}})
	require.NoError(t, err)
	baseRevision := memo.GetRevision()

	// The author commits a newer revision first.
	newer, err := ts.Service.UpdateMemo(authorCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: memo.Name, Content: "v1 body"},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"content"}},
	})
	require.NoError(t, err)
	require.EqualValues(t, baseRevision+1, newer.GetRevision())

	// The admin's edit, still based on the old revision, must not overwrite v1.
	stale := baseRevision
	_, err = ts.Service.UpdateMemo(adminCtx, &apipb.UpdateMemoRequest{
		Memo:             &apipb.Memo{Name: memo.Name, Content: "stale overwrite", Revision: &stale},
		UpdateMask:       &fieldmaskpb.FieldMask{Paths: []string{"content"}},
		ExpectedRevision: &stale,
	})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	st := status.Convert(err)
	var info *errdetails.ErrorInfo
	for _, detail := range st.Details() {
		if candidate, ok := detail.(*errdetails.ErrorInfo); ok {
			info = candidate
		}
	}
	require.NotNil(t, info)
	require.Equal(t, "MEMO_REVISION_CONFLICT", info.Reason)
	require.Equal(t, "1", info.Metadata["current_revision"])

	current, err := ts.Service.GetMemo(adminCtx, &apipb.GetMemoRequest{Name: memo.Name})
	require.NoError(t, err)
	require.Equal(t, "v1 body", current.Content, "the failed edit never overwrote the newer body")

	// Retrying against the current revision succeeds and produces revision 2.
	currentRevision := current.GetRevision()
	recovered, err := ts.Service.UpdateMemo(adminCtx, &apipb.UpdateMemoRequest{
		Memo:             &apipb.Memo{Name: memo.Name, Content: "v2 merged", Revision: &currentRevision},
		UpdateMask:       &fieldmaskpb.FieldMask{Paths: []string{"content"}},
		ExpectedRevision: &currentRevision,
	})
	require.NoError(t, err)
	require.Equal(t, "v2 merged", recovered.Content)
	require.EqualValues(t, 2, recovered.GetRevision())
}

// TestSpaceAdminRevocationReenforcesInTransaction verifies that an admin role
// revoked after the memo was read cannot be replayed into a successful write.
func TestSpaceAdminRevocationReenforcedInTransaction(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	author, err := ts.CreateRegularUser(ctx, "revoke-author")
	require.NoError(t, err)
	spaceAdmin, err := ts.CreateRegularUser(ctx, "revoke-admin")
	require.NoError(t, err)
	authorCtx := ts.CreateUserContext(ctx, author.ID)
	adminCtx := ts.CreateUserContext(ctx, spaceAdmin.ID)

	space, err := ts.Store.CreateSpace(ctx, &store.Space{UID: "revoke-space", Title: "Revoke"}, author.ID)
	require.NoError(t, err)
	_, err = ts.InviteAndAcceptSpaceMember(ctx, &store.SpaceMember{
		SpaceID: space.ID, UserID: spaceAdmin.ID, Role: store.SpaceMemberRoleAdmin,
	}, author.ID)
	require.NoError(t, err)
	spaceName := "spaces/" + space.UID

	memo, err := ts.Service.CreateMemo(authorCtx, &apipb.CreateMemoRequest{Memo: &apipb.Memo{
		Content: "before revocation", Visibility: apipb.Visibility_SPACE, Space: &spaceName,
	}})
	require.NoError(t, err)

	// Revoke the Space administrator role before the edit is submitted.
	userRole := store.SpaceMemberRoleUser
	_, err = ts.Store.UpdateSpaceMember(ctx, &store.UpdateSpaceMember{
		SpaceID: space.ID, UserID: spaceAdmin.ID, Role: &userRole,
	}, author.ID)
	require.NoError(t, err)

	_, err = ts.Service.UpdateMemo(adminCtx, &apipb.UpdateMemoRequest{
		Memo:       &apipb.Memo{Name: memo.Name, Content: "after revocation"},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"content"}},
	})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	current, err := ts.Service.GetMemo(authorCtx, &apipb.GetMemoRequest{Name: memo.Name})
	require.NoError(t, err)
	require.Equal(t, "before revocation", current.Content)
}
