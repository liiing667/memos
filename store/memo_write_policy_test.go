package store_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/usememos/memos/store"
)

func TestValidateMemoWriteSnapshotAllowsActiveSpaceAdmin(t *testing.T) {
	spaceID := int32(7)
	snapshot := &store.MemoWriteSnapshot{
		CreatorID:          1,
		RowStatus:          store.Normal,
		SpaceID:            &spaceID,
		Visibility:         store.SpaceAudience,
		SourceSpaceExists:  true,
		SourceMemberActive: false,
		ActorSpaceAdmin:    true,
		Revision:           3,
	}
	err := store.ValidateMemoWriteSnapshot(
		&store.MemoWritePolicy{ActorUserID: 2},
		&store.UpdateMemo{ID: 9, Content: ptr("edited")},
		snapshot,
	)
	require.NoError(t, err, "an active Space admin edits another member's memo in that Space")
}

func TestValidateMemoWriteSnapshotRejectsNonMember(t *testing.T) {
	spaceID := int32(7)
	snapshot := &store.MemoWriteSnapshot{
		CreatorID:          1,
		RowStatus:          store.Normal,
		SpaceID:            &spaceID,
		Visibility:         store.SpaceAudience,
		SourceSpaceExists:  true,
		SourceMemberActive: false,
		Revision:           3,
	}
	err := store.ValidateMemoWriteSnapshot(
		&store.MemoWritePolicy{ActorUserID: 2},
		&store.UpdateMemo{ID: 9, Content: ptr("edited")},
		snapshot,
	)
	require.ErrorIs(t, err, store.ErrMemoPermissionDenied, "a non-member who is neither author nor Space admin is refused at the author check")
}

func TestValidateMemoWriteSnapshotSpaceAdminAuthorityStaysInsideSpace(t *testing.T) {
	// No Space placement: a Space admin of some other Space is a stranger here.
	snapshot := &store.MemoWriteSnapshot{
		CreatorID:  1,
		RowStatus:  store.Normal,
		Visibility: store.Private,
		Revision:   1,
	}
	err := store.ValidateMemoWriteSnapshot(
		&store.MemoWritePolicy{ActorUserID: 2},
		&store.UpdateMemo{ID: 9, Content: ptr("edited")},
		snapshot,
	)
	require.ErrorIs(t, err, store.ErrMemoPermissionDenied)
}

func TestValidateMemoWriteSnapshotRejectsStaleRevision(t *testing.T) {
	expected := int64(4)
	snapshot := &store.MemoWriteSnapshot{
		CreatorID:  1,
		RowStatus:  store.Normal,
		Visibility: store.Private,
		Revision:   5,
	}
	err := store.ValidateMemoWriteSnapshot(
		&store.MemoWritePolicy{ActorUserID: 1},
		&store.UpdateMemo{ID: 9, Content: ptr("edited"), ExpectedRevision: &expected},
		snapshot,
	)
	require.ErrorIs(t, err, store.ErrMemoMutationConflict)

	expected = 5
	err = store.ValidateMemoWriteSnapshot(
		&store.MemoWritePolicy{ActorUserID: 1},
		&store.UpdateMemo{ID: 9, Content: ptr("edited"), ExpectedRevision: &expected},
		snapshot,
	)
	require.NoError(t, err, "the matching revision is accepted")
}

func ptr[T any](v T) *T {
	return &v
}
