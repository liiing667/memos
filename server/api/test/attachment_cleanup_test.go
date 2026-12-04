package test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/usememos/memos/internal/profile"
	apipb "github.com/usememos/memos/proto/gen/api"
	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/server/api"
	"github.com/usememos/memos/server/auth"
	"github.com/usememos/memos/store"
	storedb "github.com/usememos/memos/store/db"
)

type cleanupTaskHTTPJSON struct {
	Name     string `json:"name"`
	UID      string `json:"uid"`
	Status   string `json:"status"`
	Attempts int32  `json:"attempts"`
}

type cleanupTaskListHTTPJSON struct {
	Tasks         []cleanupTaskHTTPJSON `json:"tasks"`
	NextPageToken string                `json:"nextPageToken"`
}

func createLocalCleanupAttachment(
	t *testing.T,
	ts *TestService,
	ctx context.Context,
	user *store.User,
	filename string,
	reference string,
	content []byte,
) *apipb.Attachment {
	t.Helper()
	userCtx := ts.CreateUserContext(ctx, user.ID)
	attachment, err := ts.Service.CreateAttachment(userCtx, &apipb.CreateAttachmentRequest{
		Attachment: &apipb.Attachment{
			Filename: filename,
			Type:     "text/plain",
			Content:  content,
		},
	})
	require.NoError(t, err)

	uid, err := api.ExtractAttachmentUIDFromName(attachment.Name)
	require.NoError(t, err)
	localPath := filepath.Join(ts.Profile.Data, filepath.FromSlash(reference))
	require.NoError(t, os.MkdirAll(filepath.Dir(localPath), 0o700))
	require.NoError(t, os.WriteFile(localPath, content, 0o600))
	_, err = ts.Store.GetDriver().GetDB().ExecContext(ctx,
		"UPDATE attachment SET storage_type = ?, reference = ? WHERE uid = ?",
		storepb.AttachmentStorageType_LOCAL.String(), reference, uid,
	)
	require.NoError(t, err)
	return attachment
}

func cleanupTestAccessToken(t *testing.T, ts *TestService, user *store.User) string {
	t.Helper()
	token, _, err := auth.GenerateAccessTokenV2(
		user.ID,
		user.Username,
		string(user.Role),
		string(user.RowStatus),
		user.PasswordHash,
		[]byte(ts.Secret),
	)
	require.NoError(t, err)
	return token
}

func serveCleanupHTTP(t *testing.T, handler http.Handler, token, method, target string, body ...[]byte) *httptest.ResponseRecorder {
	t.Helper()
	var requestBody *[]byte
	if len(body) > 0 {
		requestBody = &body[0]
	}
	var req *http.Request
	if requestBody != nil {
		req = httptest.NewRequest(method, target, bytes.NewReader(*requestBody))
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}

func TestAttachmentCleanupRecordsRetryAndHTTPContract(t *testing.T) {
	ts := NewTestService(t)
	defer ts.Cleanup()
	ctx := context.Background()

	user, err := ts.CreateRegularUser(ctx, "attachment-cleanup-owner")
	require.NoError(t, err)
	user, err = ts.Store.GetUser(ctx, &store.FindUser{ID: &user.ID})
	require.NoError(t, err)
	userCtx := ts.CreateUserContext(ctx, user.ID)

	reference := "attachment-cleanup/main-old.txt"
	attachment := createLocalCleanupAttachment(t, ts, ctx, user, "main-old.txt", reference, []byte("main old object"))
	uid, err := api.ExtractAttachmentUIDFromName(attachment.Name)
	require.NoError(t, err)
	objectPath := filepath.Join(ts.Profile.Data, filepath.FromSlash(reference))

	failureCtx := store.WithDeleteAttachmentStorageFailpoint(userCtx)
	_, err = ts.Service.DeleteAttachment(failureCtx, &apipb.DeleteAttachmentRequest{Name: attachment.Name})
	require.Equal(t, codes.Internal, status.Code(err))
	require.ErrorContains(t, err, "attachments were deleted but storage cleanup failed")
	require.ErrorContains(t, err, store.ErrDeleteAttachmentStorageFailpoint.Error())

	deleted, err := ts.Store.GetAttachment(ctx, &store.FindAttachment{UID: &uid})
	require.NoError(t, err)
	require.Nil(t, deleted, "attachment list and library no longer contain the deleted row")
	require.FileExists(t, objectPath, "the old object remains after the committed deletion")

	failedTasks, nextToken, err := ts.Service.ListAttachmentCleanupTasks(userCtx, 100, "", "FAILED")
	require.NoError(t, err)
	require.Empty(t, nextToken)
	require.Len(t, failedTasks, 1)
	task := failedTasks[0]
	require.Equal(t, uid, task.AttachmentUID)
	require.Equal(t, user.ID, task.AttachmentCreatorID)
	require.Equal(t, store.AttachmentCleanupStatusFailed, task.Status)
	require.Equal(t, int32(1), task.Attempts)
	require.Contains(t, task.LastError, store.ErrDeleteAttachmentStorageFailpoint.Error())

	other, err := ts.CreateRegularUser(ctx, "attachment-cleanup-other")
	require.NoError(t, err)
	otherCtx := ts.CreateUserContext(ctx, other.ID)
	_, err = ts.Service.RetryAttachmentCleanupTask(otherCtx, task.UID)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	otherTasks, _, err := ts.Service.ListAttachmentCleanupTasks(otherCtx, 100, "", "")
	require.NoError(t, err)
	require.Empty(t, otherTasks)

	handler, err := ts.Service.NewHandler(ctx)
	require.NoError(t, err)
	token := cleanupTestAccessToken(t, ts, user)

	listRecorder := serveCleanupHTTP(t, handler, token, http.MethodGet, "/api/attachment-cleanup-tasks?status=FAILED")
	require.Equal(t, http.StatusOK, listRecorder.Code, listRecorder.Body.String())
	var listResponse cleanupTaskListHTTPJSON
	require.NoError(t, json.Unmarshal(listRecorder.Body.Bytes(), &listResponse))
	require.Len(t, listResponse.Tasks, 1)
	require.Equal(t, "FAILED", listResponse.Tasks[0].Status)
	require.Equal(t, "attachmentCleanupTasks/"+task.UID, listResponse.Tasks[0].Name)

	retryRecorder := serveCleanupHTTP(t, handler, token, http.MethodPost,
		"/api/attachment-cleanup-tasks/"+task.UID+"/retry")
	require.Equal(t, http.StatusOK, retryRecorder.Code, retryRecorder.Body.String())
	var retryResponse cleanupTaskHTTPJSON
	require.NoError(t, json.Unmarshal(retryRecorder.Body.Bytes(), &retryResponse))
	require.Equal(t, task.UID, retryResponse.UID)
	require.Equal(t, "SUCCEEDED", retryResponse.Status)
	require.Equal(t, int32(2), retryResponse.Attempts)
	require.NoFileExists(t, objectPath, "the retry deletes only the captured old object")

	succeededTasks, _, err := ts.Service.ListAttachmentCleanupTasks(userCtx, 100, "", "SUCCEEDED")
	require.NoError(t, err)
	require.Len(t, succeededTasks, 1)
	require.Equal(t, store.AttachmentCleanupStatusSucceeded, succeededTasks[0].Status)

	// A successful record is a no-op and cannot delete the object a second time.
	retried, err := ts.Service.RetryAttachmentCleanupTask(userCtx, task.UID)
	require.NoError(t, err)
	require.Equal(t, store.AttachmentCleanupStatusSucceeded, retried.Status)
	require.Equal(t, int32(2), retried.Attempts)
	require.NoFileExists(t, objectPath)

	// Reopening the SQLite database proves the records survive service restart.
	var databaseSequence int
	var databaseName, databaseFile string
	require.NoError(t, ts.Store.GetDriver().GetDB().QueryRowContext(ctx, "PRAGMA database_list").
		Scan(&databaseSequence, &databaseName, &databaseFile))
	require.NotEmpty(t, databaseFile)
	restartProfile := &profile.Profile{
		Data:    filepath.Dir(databaseFile),
		Driver:  "sqlite",
		DSN:     databaseFile,
		Version: "test",
	}
	restartDriver, err := storedb.NewDBDriver(restartProfile)
	require.NoError(t, err)
	restartStore := store.New(restartDriver, restartProfile)
	defer func() { require.NoError(t, restartStore.Close()) }()
	require.NoError(t, restartStore.Migrate(ctx))
	restartedTask, err := restartStore.GetAttachmentCleanupTask(ctx, &store.FindAttachmentCleanupTask{UID: &task.UID})
	require.NoError(t, err)
	require.NotNil(t, restartedTask)
	require.Equal(t, store.AttachmentCleanupStatusSucceeded, restartedTask.Status)

	interrupted, err := restartStore.CreateAttachmentCleanupTask(ctx, &store.AttachmentCleanupTask{
		UID:                 "interrupted-cleanup-task",
		AttachmentUID:       "interrupted-attachment",
		AttachmentCreatorID: user.ID,
		ActorUserID:         user.ID,
		Filename:            "interrupted.txt",
		StorageType:         storepb.AttachmentStorageType_LOCAL,
		Reference:           "interrupted.txt",
		ObjectKey:           "interrupted.txt",
		Status:              store.AttachmentCleanupStatusPending,
	})
	require.NoError(t, err)
	require.NoError(t, ts.Service.ReconcileInterruptedAttachmentCleanupTasks(ctx))
	reconciled, err := ts.Store.GetAttachmentCleanupTask(ctx, &store.FindAttachmentCleanupTask{ID: &interrupted.ID})
	require.NoError(t, err)
	require.Equal(t, store.AttachmentCleanupStatusFailed, reconciled.Status)
	require.Contains(t, reconciled.LastError, "server restarted")
}

func TestAttachmentCleanupRetryBlocksObjectWithNewReference(t *testing.T) {
	ts := NewTestService(t)
	defer ts.Cleanup()
	ctx := context.Background()

	user, err := ts.CreateRegularUser(ctx, "attachment-cleanup-reference-owner")
	require.NoError(t, err)
	userCtx := ts.CreateUserContext(ctx, user.ID)

	reference := "attachment-cleanup-guard/shared-object.txt"
	attachment := createLocalCleanupAttachment(t, ts, ctx, user, "shared-object.txt", reference, []byte("guarded object"))
	uid, err := api.ExtractAttachmentUIDFromName(attachment.Name)
	require.NoError(t, err)
	objectPath := filepath.Join(ts.Profile.Data, filepath.FromSlash(reference))

	_, err = ts.Service.DeleteAttachment(store.WithDeleteAttachmentStorageFailpoint(userCtx),
		&apipb.DeleteAttachmentRequest{Name: attachment.Name})
	require.Error(t, err)

	tasks, _, err := ts.Service.ListAttachmentCleanupTasks(userCtx, 100, "", "FAILED")
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	task := tasks[0]

	// A newer attachment now points at the same captured storage identity. This
	// models concurrent reuse or a second tab/process recreating the reference.
	_, err = ts.Store.CreateAttachment(ctx, &store.Attachment{
		UID:         "cleanup-new-reference",
		CreatorID:   user.ID,
		Filename:    "shared-object.txt",
		Type:        "text/plain",
		StorageType: storepb.AttachmentStorageType_LOCAL,
		Reference:   reference,
	})
	require.NoError(t, err)

	updated, err := ts.Service.RetryAttachmentCleanupTask(userCtx, task.UID)
	require.NoError(t, err)
	require.Equal(t, store.AttachmentCleanupStatusBlocked, updated.Status)
	require.FileExists(t, objectPath, "retry must preserve an object with a current attachment reference")

	updated, err = ts.Service.RetryAttachmentCleanupTask(userCtx, task.UID)
	require.NoError(t, err)
	require.Equal(t, store.AttachmentCleanupStatusBlocked, updated.Status)
	require.FileExists(t, objectPath)

	// The attachment library and cleanup record describe the same deleted row:
	// the old attachment name is absent while the protected task remains visible.
	oldAttachment, err := ts.Store.GetAttachment(ctx, &store.FindAttachment{UID: &uid})
	require.NoError(t, err)
	require.Nil(t, oldAttachment)
	blockedTasks, _, err := ts.Service.ListAttachmentCleanupTasks(userCtx, 100, "", "BLOCKED")
	require.NoError(t, err)
	require.Len(t, blockedTasks, 1)
}

func TestAttachmentCleanupConcurrentRetriesAreIdempotent(t *testing.T) {
	ts := NewTestService(t)
	defer ts.Cleanup()
	ctx := context.Background()

	user, err := ts.CreateRegularUser(ctx, "attachment-cleanup-concurrent-owner")
	require.NoError(t, err)
	userCtx := ts.CreateUserContext(ctx, user.ID)

	reference := "attachment-cleanup-concurrent/file.txt"
	attachment := createLocalCleanupAttachment(t, ts, ctx, user, "file.txt", reference, []byte("concurrent object"))
	objectPath := filepath.Join(ts.Profile.Data, filepath.FromSlash(reference))
	_, err = ts.Service.DeleteAttachment(store.WithDeleteAttachmentStorageFailpoint(userCtx),
		&apipb.DeleteAttachmentRequest{Name: attachment.Name})
	require.Error(t, err)

	tasks, _, err := ts.Service.ListAttachmentCleanupTasks(userCtx, 100, "", "FAILED")
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	taskUID := tasks[0].UID

	const goroutines = 8
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, retryErr := ts.Service.RetryAttachmentCleanupTask(userCtx, taskUID)
			errs <- retryErr
		}()
	}
	wg.Wait()
	close(errs)
	for retryErr := range errs {
		require.NoError(t, retryErr)
	}

	require.NoFileExists(t, objectPath)
	task, err := ts.Store.GetAttachmentCleanupTask(ctx, &store.FindAttachmentCleanupTask{UID: &taskUID})
	require.NoError(t, err)
	require.Equal(t, store.AttachmentCleanupStatusSucceeded, task.Status)
	require.Equal(t, int32(2), task.Attempts)
}
