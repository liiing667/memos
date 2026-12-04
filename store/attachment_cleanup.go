package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/lithammer/shortuuid/v4"
	"github.com/pkg/errors"
	"google.golang.org/protobuf/encoding/protojson"

	storepb "github.com/usememos/memos/proto/gen/store"
)

// AttachmentCleanupStatus is the durable lifecycle state of one deleted
// attachment's managed storage object.
type AttachmentCleanupStatus string

const (
	// AttachmentCleanupStatusPending means the cleanup record is committed and
	// its first cleanup attempt has not reached a terminal state.
	AttachmentCleanupStatusPending AttachmentCleanupStatus = "PENDING"
	// AttachmentCleanupStatusRunning is reserved for an in-process retry claim.
	AttachmentCleanupStatusRunning AttachmentCleanupStatus = "RUNNING"
	// AttachmentCleanupStatusFailed means the object deletion failed and the
	// record remains available for an explicit user retry.
	AttachmentCleanupStatusFailed AttachmentCleanupStatus = "FAILED"
	// AttachmentCleanupStatusSucceeded means the exact captured object is gone
	// (or was already absent).
	AttachmentCleanupStatusSucceeded AttachmentCleanupStatus = "SUCCEEDED"
	// AttachmentCleanupStatusBlocked means the captured object now belongs to a
	// current attachment reference and must not be deleted by retry.
	AttachmentCleanupStatusBlocked AttachmentCleanupStatus = "BLOCKED"
)

// AttachmentCleanupTask is a durable snapshot of the storage object owned by
// an attachment row that has been deleted. The snapshot is intentionally
// independent of the attachment table so a retry cannot resolve a newer
// attachment to the wrong object.
type AttachmentCleanupTask struct {
	ID                  int32
	UID                 string
	AttachmentUID       string
	AttachmentID        int32
	AttachmentCreatorID int32
	ActorUserID         int32
	Filename            string
	MimeType            string
	Size                int64
	StorageType         storepb.AttachmentStorageType
	Reference           string
	ObjectKey           string
	StorageID           string
	Payload             *storepb.AttachmentPayload

	Status     AttachmentCleanupStatus
	Attempts   int32
	LastError  string
	CreatedTs  int64
	UpdatedTs  int64
	FinishedTs *int64
}

// AttachmentSnapshot reconstructs the immutable attachment storage snapshot
// used by the object deletion driver.
func (t *AttachmentCleanupTask) AttachmentSnapshot() *Attachment {
	if t == nil {
		return nil
	}
	return &Attachment{
		ID:          t.AttachmentID,
		UID:         t.AttachmentUID,
		CreatorID:   t.AttachmentCreatorID,
		Filename:    t.Filename,
		Type:        t.MimeType,
		Size:        t.Size,
		StorageType: t.StorageType,
		Reference:   t.Reference,
		Payload:     t.Payload,
	}
}

// NewAttachmentCleanupTask builds a task for a managed LOCAL or S3 attachment.
// Database blobs and external links disappear with their attachment row or
// have no object owned by Memos, so they do not create cleanup records.
func NewAttachmentCleanupTask(attachment *Attachment, actorUserID int32) *AttachmentCleanupTask {
	if attachment == nil {
		return nil
	}
	task := &AttachmentCleanupTask{
		UID:                 shortuuid.New(),
		AttachmentUID:       attachment.UID,
		AttachmentID:        attachment.ID,
		AttachmentCreatorID: attachment.CreatorID,
		ActorUserID:         actorUserID,
		Filename:            attachment.Filename,
		MimeType:            attachment.Type,
		Size:                attachment.Size,
		StorageType:         attachment.StorageType,
		Reference:           attachment.Reference,
		Payload:             attachment.Payload,
		Status:              AttachmentCleanupStatusPending,
		CreatedTs:           time.Now().Unix(),
		UpdatedTs:           time.Now().Unix(),
	}
	if attachment.StorageType == storepb.AttachmentStorageType_S3 {
		if object := attachment.Payload.GetS3Object(); object != nil {
			task.ObjectKey = object.Key
			task.StorageID = object.StorageId
		}
		task.Reference = ""
	} else if attachment.StorageType == storepb.AttachmentStorageType_LOCAL {
		task.ObjectKey = attachment.Reference
	}
	return task
}

// FindAttachmentCleanupTask selects cleanup records.
type FindAttachmentCleanupTask struct {
	ID            *int32
	UID           *string
	AttachmentUID *string
	ObjectKey     *string
	Statuses      []AttachmentCleanupStatus
	// ViewerUserID limits non-administrators to records for attachments they
	// uploaded or deletion actions they performed.
	ViewerUserID *int32
	ViewerAdmin  bool
	Limit        *int
	Offset       *int
}

// UpdateAttachmentCleanupTask changes mutable task state.
type UpdateAttachmentCleanupTask struct {
	ID         int32
	Status     *AttachmentCleanupStatus
	Attempts   *int32
	LastError  *string
	UpdatedTs  *int64
	FinishedTs *int64
}

func (s *Store) CreateAttachmentCleanupTask(ctx context.Context, task *AttachmentCleanupTask) (*AttachmentCleanupTask, error) {
	if task == nil {
		return nil, errors.New("attachment cleanup task is required")
	}
	if task.UID == "" {
		task.UID = shortuuid.New()
	}
	now := time.Now().Unix()
	if task.CreatedTs == 0 {
		task.CreatedTs = now
	}
	if task.UpdatedTs == 0 {
		task.UpdatedTs = now
	}
	if task.Status == "" {
		task.Status = AttachmentCleanupStatusPending
	}
	payloadString := "{}"
	if task.Payload != nil {
		payloadBytes, err := protojson.Marshal(task.Payload)
		if err != nil {
			return nil, errors.Wrap(err, "failed to marshal cleanup task payload")
		}
		payloadString = string(payloadBytes)
	}

	columns := []string{
		"uid", "attachment_uid", "attachment_id", "attachment_creator_id", "actor_user_id",
		"filename", "mime_type", "size", "storage_type", "reference", "object_key", "storage_id",
		"payload", "status", "attempts", "last_error", "created_ts", "updated_ts", "finished_ts",
	}
	args := []any{
		task.UID, task.AttachmentUID, task.AttachmentID, task.AttachmentCreatorID, task.ActorUserID,
		task.Filename, task.MimeType, task.Size, attachmentCleanupStorageTypeString(task.StorageType),
		task.Reference, task.ObjectKey, task.StorageID, payloadString, string(task.Status),
		task.Attempts, task.LastError, task.CreatedTs, task.UpdatedTs, task.FinishedTs,
	}
	placeholders := make([]string, len(columns))
	for i := range columns {
		placeholders[i] = s.cleanupPlaceholder(i + 1)
	}
	query := fmt.Sprintf("INSERT INTO attachment_cleanup_task (%s) VALUES (%s)",
		joinCleanupColumns(columns), joinCleanupPlaceholders(placeholders))
	if _, err := s.driver.GetDB().ExecContext(ctx, query, args...); err != nil {
		return nil, errors.Wrap(err, "failed to create attachment cleanup task")
	}
	return s.GetAttachmentCleanupTask(ctx, &FindAttachmentCleanupTask{UID: &task.UID})
}

func (s *Store) GetAttachmentCleanupTask(ctx context.Context, find *FindAttachmentCleanupTask) (*AttachmentCleanupTask, error) {
	tasks, err := s.ListAttachmentCleanupTasks(ctx, find)
	if err != nil {
		return nil, err
	}
	if len(tasks) == 0 {
		return nil, nil
	}
	return tasks[0], nil
}

func (s *Store) ListAttachmentCleanupTasks(ctx context.Context, find *FindAttachmentCleanupTask) ([]*AttachmentCleanupTask, error) {
	if find == nil {
		find = &FindAttachmentCleanupTask{}
	}
	where := []string{"1 = 1"}
	args := []any{}
	addCondition := func(condition string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(condition, s.cleanupPlaceholder(len(args))))
	}
	if find.ID != nil {
		addCondition("id = %s", *find.ID)
	}
	if find.UID != nil {
		addCondition("uid = %s", *find.UID)
	}
	if find.AttachmentUID != nil {
		addCondition("attachment_uid = %s", *find.AttachmentUID)
	}
	if find.ObjectKey != nil {
		addCondition("object_key = %s", *find.ObjectKey)
	}
	if len(find.Statuses) > 0 {
		placeholders := make([]string, 0, len(find.Statuses))
		for _, status := range find.Statuses {
			args = append(args, string(status))
			placeholders = append(placeholders, s.cleanupPlaceholder(len(args)))
		}
		where = append(where, "status IN ("+joinCleanupPlaceholders(placeholders)+")")
	}
	if !find.ViewerAdmin && find.ViewerUserID != nil {
		args = append(args, *find.ViewerUserID, *find.ViewerUserID)
		where = append(where, fmt.Sprintf("(attachment_creator_id = %s OR actor_user_id = %s)",
			s.cleanupPlaceholder(len(args)-1), s.cleanupPlaceholder(len(args))))
	}

	limit := 100
	if find.Limit != nil {
		limit = *find.Limit
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > MaxAttachmentCleanupPageSize {
		limit = MaxAttachmentCleanupPageSize
	}
	offset := 0
	if find.Offset != nil && *find.Offset > 0 {
		offset = *find.Offset
	}

	query := "SELECT " + cleanupTaskSelectColumns + " FROM attachment_cleanup_task WHERE " +
		joinCleanupWhere(where) + " ORDER BY created_ts DESC, id DESC"
	args = append(args, limit, offset)
	query += fmt.Sprintf(" LIMIT %s OFFSET %s", s.cleanupPlaceholder(len(args)-1), s.cleanupPlaceholder(len(args)))

	rows, err := s.driver.GetDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errors.Wrap(err, "failed to list attachment cleanup tasks")
	}
	defer rows.Close()

	tasks := make([]*AttachmentCleanupTask, 0)
	for rows.Next() {
		task, err := scanAttachmentCleanupTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		return nil, errors.Wrap(err, "failed to read attachment cleanup tasks")
	}
	return tasks, nil
}

func (s *Store) UpdateAttachmentCleanupTask(ctx context.Context, update *UpdateAttachmentCleanupTask) error {
	if update == nil || update.ID <= 0 {
		return errors.New("attachment cleanup task update requires an ID")
	}
	sets := make([]string, 0, 6)
	args := make([]any, 0, 7)
	addSet := func(column string, value any) {
		args = append(args, value)
		sets = append(sets, column+" = "+s.cleanupPlaceholder(len(args)))
	}
	if update.Status != nil {
		addSet("status", string(*update.Status))
	}
	if update.Attempts != nil {
		addSet("attempts", *update.Attempts)
	}
	if update.LastError != nil {
		addSet("last_error", *update.LastError)
	}
	if update.UpdatedTs != nil {
		addSet("updated_ts", *update.UpdatedTs)
	}
	if update.FinishedTs != nil {
		addSet("finished_ts", *update.FinishedTs)
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, update.ID)
	query := "UPDATE attachment_cleanup_task SET " + joinCleanupColumns(sets) + " WHERE id = " + s.cleanupPlaceholder(len(args))
	result, err := s.driver.GetDB().ExecContext(ctx, query, args...)
	if err != nil {
		return errors.Wrap(err, "failed to update attachment cleanup task")
	}
	if rowsAffected, err := result.RowsAffected(); err == nil && rowsAffected == 0 {
		return errors.New("attachment cleanup task not found")
	}
	return nil
}

// FailInterruptedAttachmentCleanupTasks marks records left in a non-terminal
// state by a process that exited before updating the result. A restart makes
// those files retryable from the cleanup page instead of disappearing.
func (s *Store) FailInterruptedAttachmentCleanupTasks(ctx context.Context) (int64, error) {
	now := time.Now().Unix()
	query := `UPDATE attachment_cleanup_task
		SET status = 'FAILED',
			last_error = CASE WHEN last_error = '' THEN 'server restarted before cleanup completed' ELSE last_error END,
			updated_ts = ?
		WHERE status IN ('PENDING', 'RUNNING')`
	if s.profile.Driver == "postgres" {
		query = `UPDATE attachment_cleanup_task
		SET status = 'FAILED',
			last_error = CASE WHEN last_error = '' THEN 'server restarted before cleanup completed' ELSE last_error END,
			updated_ts = $1
		WHERE status IN ('PENDING', 'RUNNING')`
	}
	result, err := s.driver.GetDB().ExecContext(ctx, query, now)
	if err != nil {
		return 0, errors.Wrap(err, "failed to reconcile interrupted attachment cleanup tasks")
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return 0, errors.Wrap(err, "failed to count reconciled attachment cleanup tasks")
	}
	return rowsAffected, nil
}

// FindAttachmentsReferencingCleanupObject returns current attachment rows whose
// managed storage identity matches the task's immutable object snapshot. It
// is the concurrency/reuse guard for cleanup retries.
func (s *Store) FindAttachmentsReferencingCleanupObject(ctx context.Context, task *AttachmentCleanupTask) ([]*Attachment, error) {
	if task == nil {
		return nil, nil
	}
	var query string
	var args []any
	switch task.StorageType {
	case storepb.AttachmentStorageType_LOCAL:
		if task.Reference == "" {
			return nil, nil
		}
		if s.profile.Driver == "postgres" {
			query = "SELECT id FROM attachment WHERE storage_type = $1 AND reference = $2 ORDER BY id LIMIT 20"
		} else {
			query = "SELECT id FROM attachment WHERE storage_type = ? AND reference = ? ORDER BY id LIMIT 20"
		}
		args = []any{attachmentCleanupStorageTypeString(task.StorageType), task.Reference}
	case storepb.AttachmentStorageType_S3:
		if task.ObjectKey == "" {
			return nil, nil
		}
		quotedKey, err := json.Marshal(task.ObjectKey)
		if err != nil {
			return nil, errors.Wrap(err, "failed to encode cleanup object key")
		}
		needle := `"key":` + string(quotedKey)
		if s.profile.Driver == "postgres" {
			query = "SELECT id FROM attachment WHERE storage_type = 'S3' AND POSITION(? IN payload) > 0 ORDER BY id LIMIT 20"
		} else {
			query = "SELECT id FROM attachment WHERE storage_type = 'S3' AND INSTR(payload, ?) > 0 ORDER BY id LIMIT 20"
		}
		args = []any{needle}
	default:
		return nil, nil
	}

	rows, err := s.driver.GetDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errors.Wrap(err, "failed to find attachments referencing cleanup object")
	}
	ids := make([]int32, 0)
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, errors.Wrap(err, "failed to scan referencing attachment ID")
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, errors.Wrap(err, "failed to read referencing attachment IDs")
	}
	if err := rows.Close(); err != nil {
		return nil, errors.Wrap(err, "failed to close referencing attachment query")
	}

	attachments := make([]*Attachment, 0, len(ids))
	for _, id := range ids {
		attachment, err := s.GetAttachment(ctx, &FindAttachment{ID: &id})
		if err != nil {
			return nil, err
		}
		if attachment != nil {
			attachments = append(attachments, attachment)
		}
	}
	return attachments, nil
}

// MaxAttachmentCleanupPageSize is the largest page size accepted by cleanup task lists.
const MaxAttachmentCleanupPageSize = 100

const cleanupTaskSelectColumns = `id, uid, attachment_uid, attachment_id, attachment_creator_id, actor_user_id,
	filename, mime_type, size, storage_type, reference, object_key, storage_id, payload,
	status, attempts, last_error, created_ts, updated_ts, finished_ts`

type cleanupTaskRowScanner interface {
	Scan(dest ...any) error
}

func scanAttachmentCleanupTask(row cleanupTaskRowScanner) (*AttachmentCleanupTask, error) {
	task := &AttachmentCleanupTask{}
	var storageType string
	var payloadBytes []byte
	var finishedTs sql.NullInt64
	if err := row.Scan(
		&task.ID, &task.UID, &task.AttachmentUID, &task.AttachmentID, &task.AttachmentCreatorID,
		&task.ActorUserID, &task.Filename, &task.MimeType, &task.Size, &storageType,
		&task.Reference, &task.ObjectKey, &task.StorageID, &payloadBytes, &task.Status,
		&task.Attempts, &task.LastError, &task.CreatedTs, &task.UpdatedTs, &finishedTs,
	); err != nil {
		return nil, errors.Wrap(err, "failed to scan attachment cleanup task")
	}
	task.StorageType = storepb.AttachmentStorageType(storepb.AttachmentStorageType_value[storageType])
	if finishedTs.Valid {
		task.FinishedTs = &finishedTs.Int64
	}
	payload := &storepb.AttachmentPayload{}
	if len(payloadBytes) > 0 {
		if err := protojson.Unmarshal(payloadBytes, payload); err != nil {
			return nil, errors.Wrap(err, "failed to unmarshal attachment cleanup payload")
		}
	}
	task.Payload = payload
	return task, nil
}

func attachmentCleanupStorageTypeString(storageType storepb.AttachmentStorageType) string {
	if storageType == storepb.AttachmentStorageType_ATTACHMENT_STORAGE_TYPE_UNSPECIFIED {
		return ""
	}
	return storageType.String()
}

func (s *Store) cleanupPlaceholder(index int) string {
	if s.profile.Driver == "postgres" {
		return fmt.Sprintf("$%d", index)
	}
	return "?"
}

func joinCleanupColumns(columns []string) string {
	result := ""
	for i, column := range columns {
		if i > 0 {
			result += ", "
		}
		result += column
	}
	return result
}

func joinCleanupPlaceholders(placeholders []string) string {
	return joinCleanupColumns(placeholders)
}

func joinCleanupWhere(conditions []string) string {
	return strings.Join(conditions, " AND ")
}
