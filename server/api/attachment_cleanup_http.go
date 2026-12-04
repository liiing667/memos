package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/usememos/memos/internal/httphandler"
	"github.com/usememos/memos/server/auth"
	"github.com/usememos/memos/store"
)

// attachmentCleanupTasksPath is the native JSON transport for durable
// attachment storage cleanup records. The Connect/proto attachment API remains
// the primary service surface; this small resource backs the cleanup records
// page and its explicit retry action.
const attachmentCleanupTasksPath = "/api/attachment-cleanup-tasks"

type attachmentCleanupTaskJSON struct {
	UID                 string `json:"uid"`
	Name                string `json:"name"`
	AttachmentName      string `json:"attachmentName"`
	AttachmentUID       string `json:"attachmentUid"`
	AttachmentCreatorID int32  `json:"attachmentCreatorId"`
	ActorUserID         int32  `json:"actorUserId"`
	Filename            string `json:"filename"`
	MimeType            string `json:"mimeType"`
	Size                int64  `json:"size"`
	StorageType         string `json:"storageType"`
	Status              string `json:"status"`
	Attempts            int32  `json:"attempts"`
	LastError           string `json:"lastError,omitempty"`
	CreatedAt           int64  `json:"createdAt"`
	UpdatedAt           int64  `json:"updatedAt"`
	FinishedAt          *int64 `json:"finishedAt,omitempty"`
}

type attachmentCleanupTaskListJSON struct {
	Tasks         []attachmentCleanupTaskJSON `json:"tasks"`
	NextPageToken string                      `json:"nextPageToken,omitempty"`
}

func (s *APIService) serveAttachmentCleanupHTTP(w http.ResponseWriter, r *http.Request) {
	setAPIResponseNoStoreHeaders(w.Header())

	// Use the same Bearer/PAT authentication policy as the Connect and
	// gRPC-Gateway API transports. The refresh cookie is only for token refresh.
	authorizer := NewAuthorizer(s.Store, s.Secret).WithRateLimiter(s.RateLimiter)
	authResult := authorizer.Authenticate(r.Context(), r.Header.Get("Authorization"))
	if authResult == nil {
		writeGatewayAuthorizationError(w, ErrUnauthenticated)
		return
	}
	if throttleErr := authorizer.Throttle(r.Context(), attachmentCleanupTasksPath, authResult); throttleErr != nil {
		writeGatewayStatusError(w, throttleErr)
		return
	}

	ctx := auth.ApplyToContext(r.Context(), authResult)
	r = r.WithContext(ctx)

	resourcePath := strings.TrimPrefix(r.URL.Path, attachmentCleanupTasksPath)
	switch {
	case r.Method == http.MethodGet && resourcePath == "":
		pageSize, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
		tasks, nextPageToken, listErr := s.ListAttachmentCleanupTasks(
			r.Context(),
			pageSize,
			r.URL.Query().Get("pageToken"),
			r.URL.Query().Get("status"),
		)
		if listErr != nil {
			writeGatewayStatusError(w, listErr)
			return
		}
		response := attachmentCleanupTaskListJSON{
			Tasks:         make([]attachmentCleanupTaskJSON, 0, len(tasks)),
			NextPageToken: nextPageToken,
		}
		for _, task := range tasks {
			response.Tasks = append(response.Tasks, convertAttachmentCleanupTaskToJSON(task))
		}
		_ = httphandler.JSON(w, http.StatusOK, response)

	case r.Method == http.MethodPost && isAttachmentCleanupRetryPath(resourcePath):
		taskUID := attachmentCleanupRetryUID(resourcePath)
		task, retryErr := s.RetryAttachmentCleanupTask(r.Context(), taskUID)
		if retryErr != nil {
			writeGatewayStatusError(w, retryErr)
			return
		}
		_ = httphandler.JSON(w, http.StatusOK, convertAttachmentCleanupTaskToJSON(task))

	default:
		httphandler.NotFound(w, r)
	}
}

func isAttachmentCleanupRetryPath(resourcePath string) bool {
	uid := attachmentCleanupRetryUID(resourcePath)
	return uid != ""
}

func attachmentCleanupRetryUID(resourcePath string) string {
	path := strings.Trim(resourcePath, "/")
	if path == "" {
		return ""
	}
	if name, action, found := strings.Cut(path, ":"); found && action == "retry" {
		return name
	}
	if strings.HasSuffix(path, "/retry") {
		return strings.TrimSuffix(path, "/retry")
	}
	return ""
}

func convertAttachmentCleanupTaskToJSON(task *store.AttachmentCleanupTask) attachmentCleanupTaskJSON {
	return attachmentCleanupTaskJSON{
		UID:                 task.UID,
		Name:                "attachmentCleanupTasks/" + task.UID,
		AttachmentName:      AttachmentNamePrefix + task.AttachmentUID,
		AttachmentUID:       task.AttachmentUID,
		AttachmentCreatorID: task.AttachmentCreatorID,
		ActorUserID:         task.ActorUserID,
		Filename:            task.Filename,
		MimeType:            task.MimeType,
		Size:                task.Size,
		StorageType:         task.StorageType.String(),
		Status:              string(task.Status),
		Attempts:            task.Attempts,
		LastError:           task.LastError,
		CreatedAt:           task.CreatedTs,
		UpdatedAt:           task.UpdatedTs,
		FinishedAt:          task.FinishedTs,
	}
}
