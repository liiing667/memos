package api

import (
	"context"
	"encoding/base64"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/usememos/memos/core/access"
	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

// attachmentCleanupPageSize is the default and maximum page size for the
// cleanup records API and page.
const attachmentCleanupPageSize = 50

// attachmentCleanupTaskLocks serializes in-process retry attempts for one task.
// Object deletion itself is idempotent, but the lock keeps status transitions
// and safety checks deterministic when two tabs retry the same record.
type attachmentCleanupTaskLocks struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func (l *attachmentCleanupTaskLocks) lock(taskUID string) func() {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = make(map[string]*sync.Mutex)
	}
	mu := l.locks[taskUID]
	if mu == nil {
		mu = &sync.Mutex{}
		l.locks[taskUID] = mu
	}
	l.mu.Unlock()

	mu.Lock()
	return func() {
		mu.Unlock()
		l.mu.Lock()
		if l.locks[taskUID] == mu {
			delete(l.locks, taskUID)
		}
		l.mu.Unlock()
	}
}

// ListAttachmentCleanupTasks returns the cleanup records visible to the caller.
// Administrators see every record; other users see records for attachments
// they uploaded or deletion actions they performed.
func (s *APIService) ListAttachmentCleanupTasks(
	ctx context.Context,
	pageSize int,
	pageToken string,
	statusFilter string,
) ([]*store.AttachmentCleanupTask, string, error) {
	user, err := s.fetchCurrentUser(ctx)
	if err != nil {
		return nil, "", status.Errorf(codes.Internal, "failed to get current user: %v", err)
	}
	if user == nil {
		return nil, "", status.Error(codes.Unauthenticated, "user not authenticated")
	}

	filterStatus, err := normalizeAttachmentCleanupStatusFilter(statusFilter)
	if err != nil {
		return nil, "", err
	}
	limit := normalizeAttachmentCleanupPageSize(pageSize)
	offset, err := decodeAttachmentCleanupPageToken(pageToken)
	if err != nil {
		return nil, "", status.Errorf(codes.InvalidArgument, "invalid page token: %v", err)
	}

	find := &store.FindAttachmentCleanupTask{
		Limit:        &limit,
		Offset:       &offset,
		ViewerUserID: &user.ID,
		ViewerAdmin:  access.IsInstanceAdmin(user),
	}
	if filterStatus != "" {
		find.Statuses = []store.AttachmentCleanupStatus{filterStatus}
	}
	tasks, err := s.Store.ListAttachmentCleanupTasks(ctx, find)
	if err != nil {
		return nil, "", status.Errorf(codes.Internal, "failed to list attachment cleanup tasks: %v", err)
	}

	nextPageToken := ""
	if len(tasks) == limit {
		nextPageToken = encodeAttachmentCleanupPageToken(offset + limit)
	}
	return tasks, nextPageToken, nil
}

// RetryAttachmentCleanupTask retries exactly one durable cleanup record.
// Succeeded records are idempotent no-ops; blocked records are never deleted.
func (s *APIService) RetryAttachmentCleanupTask(ctx context.Context, taskUID string) (*store.AttachmentCleanupTask, error) {
	uid, err := ValidateAndGenerateUID(taskUID)
	if err != nil {
		return nil, err
	}
	user, err := s.fetchCurrentUser(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get current user: %v", err)
	}
	if user == nil {
		return nil, status.Error(codes.Unauthenticated, "user not authenticated")
	}

	task, err := s.Store.GetAttachmentCleanupTask(ctx, &store.FindAttachmentCleanupTask{UID: &uid})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get attachment cleanup task: %v", err)
	}
	if task == nil {
		return nil, status.Errorf(codes.NotFound, "attachment cleanup task not found: %s", uid)
	}
	if !canManageAttachmentCleanupTask(user, task) {
		return nil, status.Error(codes.PermissionDenied, "permission denied")
	}

	releaseLock := s.attachmentCleanupLocks.lock(task.UID)
	defer releaseLock()
	// Reload after acquiring the lock so a concurrent retry cannot act on a
	// stale terminal state.
	task, err = s.Store.GetAttachmentCleanupTask(ctx, &store.FindAttachmentCleanupTask{UID: &uid})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to reload attachment cleanup task: %v", err)
	}
	if task == nil {
		return nil, status.Errorf(codes.NotFound, "attachment cleanup task not found: %s", uid)
	}
	if task.Status == store.AttachmentCleanupStatusSucceeded {
		return task, nil
	}
	if task.Status == store.AttachmentCleanupStatusBlocked {
		return task, nil
	}

	task, err = s.processAttachmentCleanupTask(ctx, task, nil)
	if err != nil {
		return task, status.Errorf(codes.Internal, "attachment cleanup retry failed: %v", err)
	}
	return task, nil
}

// ReconcileInterruptedAttachmentCleanupTasks moves records left in a pending
// state by a crashed process to failed so they appear as retryable after restart.
func (s *APIService) ReconcileInterruptedAttachmentCleanupTasks(ctx context.Context) error {
	count, err := s.Store.FailInterruptedAttachmentCleanupTasks(ctx)
	if err != nil {
		return err
	}
	if count > 0 {
		slog.Info("marked interrupted attachment cleanup tasks as failed", slog.Int64("count", count))
	}
	return nil
}

func canManageAttachmentCleanupTask(user *store.User, task *store.AttachmentCleanupTask) bool {
	if user == nil || task == nil || user.RowStatus != store.Normal {
		return false
	}
	if access.IsInstanceAdmin(user) {
		return true
	}
	return user.ID == task.AttachmentCreatorID || user.ID == task.ActorUserID
}

func attachmentCleanupTaskSupported(attachment *store.Attachment) bool {
	if attachment == nil {
		return false
	}
	return attachment.StorageType == storepb.AttachmentStorageType_LOCAL ||
		attachment.StorageType == storepb.AttachmentStorageType_S3
}

// processAttachmentCleanupTask deletes the exact object snapshot captured in
// the task. It first refuses when a current attachment references the same
// storage identity, which covers concurrent reuse of a key/path.
func (s *APIService) processAttachmentCleanupTask(
	ctx context.Context,
	task *store.AttachmentCleanupTask,
	instanceStorageSetting *storepb.InstanceStorageSetting,
) (*store.AttachmentCleanupTask, error) {
	if task == nil {
		return nil, errors.New("attachment cleanup task is required")
	}
	// Object cleanup can outlive the HTTP request that triggered a retry. Keep
	// the failpoint values while detaching from request cancellation.
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	references, err := s.Store.FindAttachmentsReferencingCleanupObject(cleanupCtx, task)
	if err != nil {
		return s.recordAttachmentCleanupFailure(cleanupCtx, task, err)
	}
	snapshot := task.AttachmentSnapshot()
	for _, reference := range references {
		if hasSameManagedStorageObject(reference, snapshot) {
			message := "a current attachment references this storage object; the captured object was preserved"
			now := time.Now().Unix()
			task.Status = store.AttachmentCleanupStatusBlocked
			task.Attempts++
			task.LastError = message
			task.UpdatedTs = now
			if updateErr := s.Store.UpdateAttachmentCleanupTask(cleanupCtx, &store.UpdateAttachmentCleanupTask{
				ID:        task.ID,
				Status:    &task.Status,
				Attempts:  &task.Attempts,
				LastError: &task.LastError,
				UpdatedTs: &task.UpdatedTs,
			}); updateErr != nil {
				slog.Error("failed to mark attachment cleanup task blocked",
					slog.String("task_uid", task.UID), slog.Any("error", updateErr))
			}
			return task, nil
		}
	}

	if err := s.Store.DeleteAttachmentStorageWithInstanceSetting(cleanupCtx, snapshot, instanceStorageSetting); err != nil {
		return s.recordAttachmentCleanupFailure(cleanupCtx, task, err)
	}

	now := time.Now().Unix()
	status := store.AttachmentCleanupStatusSucceeded
	attempts := task.Attempts + 1
	lastError := ""
	finishedTs := now
	task.Status = status
	task.Attempts = attempts
	task.LastError = lastError
	task.UpdatedTs = now
	task.FinishedTs = &finishedTs
	if err := s.Store.UpdateAttachmentCleanupTask(cleanupCtx, &store.UpdateAttachmentCleanupTask{
		ID:         task.ID,
		Status:     &status,
		Attempts:   &attempts,
		LastError:  &lastError,
		UpdatedTs:  &now,
		FinishedTs: &finishedTs,
	}); err != nil {
		// The object is already gone. A later retry is idempotent and will repair
		// the status; do not turn a successful deletion into a storage failure.
		slog.Error("failed to mark attachment cleanup task succeeded",
			slog.String("task_uid", task.UID), slog.Any("error", err))
	}
	return task, nil
}

func (s *APIService) recordAttachmentCleanupFailure(
	ctx context.Context,
	task *store.AttachmentCleanupTask,
	cause error,
) (*store.AttachmentCleanupTask, error) {
	message := truncateAttachmentCleanupError(cause.Error())
	now := time.Now().Unix()
	status := store.AttachmentCleanupStatusFailed
	attempts := task.Attempts + 1
	task.Status = status
	task.Attempts = attempts
	task.LastError = message
	task.UpdatedTs = now
	if err := s.Store.UpdateAttachmentCleanupTask(ctx, &store.UpdateAttachmentCleanupTask{
		ID:        task.ID,
		Status:    &status,
		Attempts:  &attempts,
		LastError: &message,
		UpdatedTs: &now,
	}); err != nil {
		slog.Error("failed to record attachment cleanup failure",
			slog.String("task_uid", task.UID), slog.Any("error", err))
	}
	return task, cause
}

func truncateAttachmentCleanupError(message string) string {
	const maxRunes = 1000
	runes := []rune(strings.TrimSpace(message))
	if len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes]) + "…"
}

func normalizeAttachmentCleanupPageSize(pageSize int) int {
	if pageSize <= 0 {
		return attachmentCleanupPageSize
	}
	if pageSize > store.MaxAttachmentCleanupPageSize {
		return store.MaxAttachmentCleanupPageSize
	}
	return pageSize
}

func normalizeAttachmentCleanupStatusFilter(statusFilter string) (store.AttachmentCleanupStatus, error) {
	switch store.AttachmentCleanupStatus(strings.ToUpper(strings.TrimSpace(statusFilter))) {
	case "", store.AttachmentCleanupStatusPending, store.AttachmentCleanupStatusRunning,
		store.AttachmentCleanupStatusFailed, store.AttachmentCleanupStatusSucceeded,
		store.AttachmentCleanupStatusBlocked:
		return store.AttachmentCleanupStatus(strings.ToUpper(strings.TrimSpace(statusFilter))), nil
	default:
		return "", status.Errorf(codes.InvalidArgument, "invalid cleanup task status: %q", statusFilter)
	}
}

func encodeAttachmentCleanupPageToken(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(offset)))
}

func decodeAttachmentCleanupPageToken(pageToken string) (int, error) {
	if strings.TrimSpace(pageToken) == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(pageToken)
	if err != nil {
		return 0, err
	}
	offset, err := strconv.Atoi(string(raw))
	if err != nil || offset < 0 {
		return 0, errors.New("invalid offset")
	}
	return offset, nil
}
