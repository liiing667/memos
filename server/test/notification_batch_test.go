package test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/store"
)

type notificationBatchResult struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

type notificationBatchResponse struct {
	Results        []notificationBatchResult `json:"results"`
	SucceededCount int                       `json:"succeededCount"`
	FailedCount    int                       `json:"failedCount"`
	SkippedCount   int                       `json:"skippedCount"`
	RequestedCount int                       `json:"requestedCount"`
}

func decodeNotificationBatch(t *testing.T, body []byte) notificationBatchResponse {
	t.Helper()
	var response notificationBatchResponse
	require.NoError(t, json.Unmarshal(body, &response))
	return response
}

func createTestInbox(t *testing.T, inst *instance, receiver *store.User, status store.InboxStatus) *store.Inbox {
	t.Helper()
	inbox, err := inst.server.Store.CreateInbox(t.Context(), &store.Inbox{
		SenderID:   receiver.ID,
		ReceiverID: receiver.ID,
		Status:     status,
	})
	require.NoError(t, err)
	return inbox
}

func createCommentTestInbox(t *testing.T, inst *instance, receiver *store.User, parentMemoID, commentMemoID int32, status store.InboxStatus) *store.Inbox {
	t.Helper()
	inbox, err := inst.server.Store.CreateInbox(t.Context(), &store.Inbox{
		SenderID:   receiver.ID,
		ReceiverID: receiver.ID,
		Status:     status,
		Message: &storepb.InboxMessage{
			Type: storepb.InboxMessage_MEMO_COMMENT,
			Payload: &storepb.InboxMessage_MemoComment{MemoComment: &storepb.InboxMessage_MemoCommentPayload{
				MemoId:        commentMemoID,
				RelatedMemoId: parentMemoID,
			}},
		},
	})
	require.NoError(t, err)
	return inbox
}

func requireInboxStatus(t *testing.T, inst *instance, id int32, want store.InboxStatus) {
	t.Helper()
	inboxes, err := inst.server.Store.ListInboxes(t.Context(), &store.FindInbox{ID: &id})
	require.NoError(t, err)
	require.Len(t, inboxes, 1)
	require.Equal(t, want, inboxes[0].Status)
}

func notificationName(username string, id int32) string {
	return "users/" + username + "/notifications/" + strconv.FormatInt(int64(id), 10)
}

func TestNotificationBatchUpdateContract(t *testing.T) {
	inst := bootInstance(t.Context(), t, instanceOptions{instanceURL: "http://127.0.0.1"})
	inst.createAdmin(t)
	token := inst.signIn(t)

	username := testAdminUsername
	admin, err := inst.server.Store.GetUser(t.Context(), &store.FindUser{Username: &username})
	require.NoError(t, err)
	require.NotNil(t, admin)

	parentMemo, err := inst.server.Store.CreateMemo(t.Context(), &store.Memo{
		UID:        "batch-parent-memo",
		CreatorID:  admin.ID,
		Content:    "Parent memo",
		Visibility: store.Private,
	})
	require.NoError(t, err)
	commentMemo, err := inst.server.Store.CreateMemo(t.Context(), &store.Memo{
		UID:        "batch-comment-memo",
		CreatorID:  admin.ID,
		Content:    "Comment memo",
		Visibility: store.Private,
	})
	require.NoError(t, err)

	first := createCommentTestInbox(t, inst, admin, parentMemo.ID, commentMemo.ID, store.UNREAD)
	second := createCommentTestInbox(t, inst, admin, parentMemo.ID, commentMemo.ID, store.UNREAD)

	path := "/api/users/" + testAdminUsername + "/notifications:batchUpdate"
	requestBody := map[string]any{
		"names": []string{
			notificationName(testAdminUsername, first.ID),
			notificationName(testAdminUsername, second.ID),
		},
		"status": "ARCHIVED",
	}

	// The batch route is authenticated like every other /api write.
	status, body := inst.do(t, http.MethodPost, path, "", requestBody)
	require.Equal(t, http.StatusUnauthorized, status, body)

	status, body = inst.do(t, http.MethodPost, path, token, requestBody)
	require.Equal(t, http.StatusOK, status, body)
	response := decodeNotificationBatch(t, body)
	require.Equal(t, 2, response.RequestedCount)
	require.Equal(t, 2, response.SucceededCount)
	require.Equal(t, 0, response.FailedCount)
	require.Len(t, response.Results, 2)
	for _, result := range response.Results {
		require.True(t, result.OK, result.Message)
		require.Equal(t, "ARCHIVED", result.Status)
	}

	requireInboxStatus(t, inst, first.ID, store.ARCHIVED)
	requireInboxStatus(t, inst, second.ID, store.ARCHIVED)

	// A notification arriving after the frozen batch was submitted is outside its names.
	newArrival := createCommentTestInbox(t, inst, admin, parentMemo.ID, commentMemo.ID, store.UNREAD)
	requireInboxStatus(t, inst, newArrival.ID, store.UNREAD)

	// Repeating the same batch is idempotent and cannot move archived items back.
	status, body = inst.do(t, http.MethodPost, path, token, requestBody)
	require.Equal(t, http.StatusOK, status, body)
	repeated := decodeNotificationBatch(t, body)
	require.Equal(t, 2, repeated.SucceededCount)
	require.Equal(t, 0, repeated.FailedCount)
	requireInboxStatus(t, inst, first.ID, store.ARCHIVED)

	// A second signed-in consumer (another tab / re-login) reads the same durable state.
	secondToken := inst.signIn(t)
	status, body = inst.do(t, http.MethodGet, "/api/users/"+testAdminUsername+"/notifications", secondToken, nil)
	require.Equal(t, http.StatusOK, status, body)
	var listed struct {
		Notifications []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"notifications"`
	}
	require.NoError(t, json.Unmarshal(body, &listed))
	statuses := map[string]string{}
	for _, notification := range listed.Notifications {
		statuses[notification.Name] = notification.Status
	}
	require.Equal(t, "ARCHIVED", statuses[notificationName(testAdminUsername, first.ID)])
	require.Equal(t, "ARCHIVED", statuses[notificationName(testAdminUsername, second.ID)])
	require.Equal(t, "UNREAD", statuses[notificationName(testAdminUsername, newArrival.ID)])
}

func TestNotificationBatchReturnsPerItemFailuresAndKeepsRetryableState(t *testing.T) {
	inst := bootInstance(t.Context(), t, instanceOptions{instanceURL: "http://127.0.0.1"})
	inst.createAdmin(t)
	token := inst.signIn(t)

	username := testAdminUsername
	admin, err := inst.server.Store.GetUser(t.Context(), &store.FindUser{Username: &username})
	require.NoError(t, err)
	existing := createTestInbox(t, inst, admin, store.UNREAD)

	path := "/api/users/" + testAdminUsername + "/notifications:batchUpdate"
	requestBody := map[string]any{
		"names": []string{
			notificationName(testAdminUsername, existing.ID),
			notificationName(testAdminUsername, 999999),
			"users/" + testAdminUsername + "/notifications/not-a-number",
		},
		"status": "ARCHIVED",
	}

	status, body := inst.do(t, http.MethodPost, path, token, requestBody)
	require.Equal(t, http.StatusOK, status, body)
	response := decodeNotificationBatch(t, body)
	require.Equal(t, 3, response.RequestedCount)
	require.Equal(t, 1, response.SucceededCount)
	require.Equal(t, 0, response.FailedCount)
	require.Equal(t, 2, response.SkippedCount)
	require.Len(t, response.Results, 3)

	byName := map[string]notificationBatchResult{}
	for _, result := range response.Results {
		byName[result.Name] = result
	}
	require.True(t, byName[notificationName(testAdminUsername, existing.ID)].OK)
	missing := byName[notificationName(testAdminUsername, 999999)]
	require.False(t, missing.OK)
	require.Equal(t, "NotFound", missing.Code)
	invalid := byName["users/"+testAdminUsername+"/notifications/not-a-number"]
	require.False(t, invalid.OK)
	require.Equal(t, "InvalidArgument", invalid.Code)

	requireInboxStatus(t, inst, existing.ID, store.ARCHIVED)
}

func TestNotificationBatchRejectsUnreadTarget(t *testing.T) {
	inst := bootInstance(t.Context(), t, instanceOptions{instanceURL: "http://127.0.0.1"})
	inst.createAdmin(t)
	token := inst.signIn(t)

	status, body := inst.do(t, http.MethodPost, "/api/users/"+testAdminUsername+"/notifications:batchUpdate", token, map[string]any{
		"names":  []string{"users/" + testAdminUsername + "/notifications/1"},
		"status": "UNREAD",
	})
	require.Equal(t, http.StatusBadRequest, status, body)
}
