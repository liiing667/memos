package test

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

// errQuotaRefused stands in for a core/usagelimit refusal in this
// store-layer test, which cannot import core by the package layering rules.
var errQuotaRefused = fmt.Errorf("storage quota refused")

// TestCreateAttachmentWithinQuotaSerializesConcurrentUploads proves the quota
// judgment and the attachment row that books the usage share one recoverable
// serializable commit boundary: with room for only one of two equally sized
// files, concurrent uploads end with exactly one committed row and one
// refusal, never with both rows overshooting the limit together.
func TestCreateAttachmentWithinQuotaSerializesConcurrentUploads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := NewTestingStore(ctx, t)
	defer ts.Close()

	owner, err := ts.CreateUser(ctx, &store.User{Username: "quota-owner", Role: store.RoleUser, PasswordHash: "hash"})
	require.NoError(t, err)

	const (
		fileSize  int64 = 60
		hardLimit int64 = 100
	)
	// The check reads its usage through the same transaction it inserts in,
	// exactly as core/usagelimit.CheckStorageInTx does in production.
	quotaCheck := func(ctx context.Context, tx *sql.Tx) error {
		used, err := ts.GetAttachmentStorageUsageTx(ctx, tx, owner.ID)
		if err != nil {
			return err
		}
		if used+fileSize > hardLimit {
			return errQuotaRefused
		}
		return nil
	}
	create := func(uid string) (*store.Attachment, error) {
		return ts.CreateAttachmentWithinQuota(ctx, &store.Attachment{
			UID:       uid,
			CreatorID: owner.ID,
			Filename:  "race.bin",
			Type:      "application/octet-stream",
			Size:      fileSize,
			Blob:      []byte(uid),
		}, quotaCheck)
	}

	for round := range 10 {
		start := make(chan struct{})
		var wg sync.WaitGroup
		results := make(chan error, 2)
		for i := range 2 {
			wg.Go(func() {
				<-start
				_, err := create(fmt.Sprintf("quota-race-%d-%d", round, i))
				results <- err
			})
		}
		close(start)
		wg.Wait()
		close(results)

		var accepted, refused int
		for err := range results {
			switch {
			case err == nil:
				accepted++
			case err == errQuotaRefused:
				refused++
			default:
				t.Fatalf("round %d: unexpected error %v", round, err)
			}
		}
		require.Equal(t, 1, accepted, "round %d: exactly one racing upload commits", round)
		require.Equal(t, 1, refused, "round %d: the other racing upload is refused", round)

		used, err := ts.GetAttachmentStorageUsage(ctx, owner.ID)
		require.NoError(t, err)
		require.Equal(t, fileSize, used, "round %d: committed usage stays within the hard limit", round)

		rows, err := ts.ListAttachments(ctx, &store.FindAttachment{CreatorID: &owner.ID, SkipDefaultLimit: true})
		require.NoError(t, err)
		require.Len(t, rows, 1, "round %d: a refusal leaves no row behind", round)

		require.NoError(t, ts.DeleteAttachment(ctx, &store.DeleteAttachment{ID: rows[0].ID}))
	}

	// A nil check keeps the plain create path working for callers without a
	// storage limit, and external links still do not count toward usage.
	external, err := ts.CreateAttachmentWithinQuota(ctx, &store.Attachment{
		UID: "quota-external", CreatorID: owner.ID, Filename: "link", Size: 1 << 20,
		StorageType: storepb.AttachmentStorageType_EXTERNAL, Reference: "https://example.com/a",
	}, nil)
	require.NoError(t, err)
	require.NotNil(t, external)
	used, err := ts.GetAttachmentStorageUsage(ctx, owner.ID)
	require.NoError(t, err)
	require.Zero(t, used, "external links are not booked as storage usage")
}
