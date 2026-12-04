package test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/usememos/memos/server/auth"
	"github.com/usememos/memos/store"
)

func batchNotificationName(username string, id int32) string {
	return "users/" + username + "/notifications/" + strconv.FormatInt(int64(id), 10)
}

func serveNotificationBatch(t *testing.T, ts *TestService, token string, payload map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	handler, err := ts.Service.NewHandler(context.Background())
	require.NoError(t, err)

	body, err := json.Marshal(payload)
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/api/users/batch-owner/notifications:batchUpdate", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestNotificationBatchHTTPHandlerReturnsItemResults(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	owner, err := ts.CreateRegularUser(ctx, "batch-owner")
	require.NoError(t, err)
	token, _, err := auth.GenerateAccessTokenV2(
		owner.ID,
		owner.Username,
		string(owner.Role),
		string(owner.RowStatus),
		owner.PasswordHash,
		[]byte(ts.Secret),
	)
	require.NoError(t, err)

	inbox, err := ts.Store.CreateInbox(ctx, &store.Inbox{
		SenderID:   owner.ID,
		ReceiverID: owner.ID,
		Status:     store.UNREAD,
	})
	require.NoError(t, err)

	recorder := serveNotificationBatch(t, ts, "", map[string]any{
		"names":  []string{batchNotificationName(owner.Username, inbox.ID)},
		"status": "ARCHIVED",
	})
	require.Equal(t, http.StatusUnauthorized, recorder.Code)

	recorder = serveNotificationBatch(t, ts, token, map[string]any{
		"names": []string{
			batchNotificationName(owner.Username, inbox.ID),
			batchNotificationName(owner.Username, 999999),
			"users/batch-owner/notifications/not-a-number",
		},
		"status": "ARCHIVED",
	})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Results []struct {
			Name    string `json:"name"`
			OK      bool   `json:"ok"`
			Code    string `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"results"`
		SucceededCount int `json:"succeededCount"`
		FailedCount    int `json:"failedCount"`
		SkippedCount   int `json:"skippedCount"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, 1, response.SucceededCount)
	require.Equal(t, 0, response.FailedCount)
	require.Equal(t, 2, response.SkippedCount)
	require.Len(t, response.Results, 3)

	byName := map[string]struct {
		OK   bool
		Code string
	}{}
	for _, result := range response.Results {
		byName[result.Name] = struct {
			OK   bool
			Code string
		}{OK: result.OK, Code: result.Code}
	}
	require.True(t, byName[batchNotificationName(owner.Username, inbox.ID)].OK)
	require.Equal(t, "NotFound", byName[batchNotificationName(owner.Username, 999999)].Code)
	require.Equal(t, "InvalidArgument", byName["users/batch-owner/notifications/not-a-number"].Code)

	inboxes, err := ts.Store.ListInboxes(ctx, &store.FindInbox{ID: &inbox.ID})
	require.NoError(t, err)
	require.Len(t, inboxes, 1)
	require.Equal(t, store.ARCHIVED, inboxes[0].Status)

	invalidStatus := serveNotificationBatch(t, ts, token, map[string]any{
		"names":  []string{batchNotificationName(owner.Username, inbox.ID)},
		"status": "UNREAD",
	})
	require.Equal(t, http.StatusBadRequest, invalidStatus.Code)
}
