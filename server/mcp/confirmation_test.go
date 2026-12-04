package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/usememos/memos/internal/profile"
)

type confirmationFakeAPI struct {
	deleteMemoHits  atomic.Int64
	patchMemberHits atomic.Int64
	memoUpdatedAt   string
	spaceRole       string
}

func newConfirmationFakeAPI() *confirmationFakeAPI {
	return &confirmationFakeAPI{
		memoUpdatedAt: "2026-12-04T00:00:00Z",
		spaceRole:     "ADMIN",
	}
}

func (f *confirmationFakeAPI) mux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/auth/me", func(w http.ResponseWriter, _ *http.Request) {
		writeConfirmationTestJSON(w, http.StatusOK, map[string]any{
			"user": map[string]any{"name": "users/admin", "username": "admin", "role": "ADMIN"},
		})
	})
	mux.HandleFunc("DELETE /api/memos/{memo}", func(w http.ResponseWriter, _ *http.Request) {
		f.deleteMemoHits.Add(1)
		writeConfirmationTestJSON(w, http.StatusOK, map[string]any{})
	})
	mux.HandleFunc("GET /api/memos/{memo}/attachments", func(w http.ResponseWriter, _ *http.Request) {
		writeConfirmationTestJSON(w, http.StatusOK, map[string]any{
			"attachments": []any{map[string]any{
				"name": "attachments/dup-file", "filename": "duplicate.txt", "type": "text/plain", "size": 12,
			}},
		})
	})
	mux.HandleFunc("GET /api/memos/{memo}", func(w http.ResponseWriter, r *http.Request) {
		writeConfirmationTestJSON(w, http.StatusOK, map[string]any{
			"name":         "memos/" + r.PathValue("memo"),
			"content":      "# Duplicate cleanup\n\nDuplicate note with attachment.",
			"snippet":      "Duplicate cleanup",
			"creator":      "users/admin",
			"visibility":   "PRIVATE",
			"updateTime":   f.memoUpdatedAt,
			"commentCount": 0,
		})
	})
	mux.HandleFunc("GET /api/memos", func(w http.ResponseWriter, _ *http.Request) {
		writeConfirmationTestJSON(w, http.StatusOK, map[string]any{"memos": []any{}})
	})
	mux.HandleFunc("GET /api/spaces/{space}", func(w http.ResponseWriter, r *http.Request) {
		writeConfirmationTestJSON(w, http.StatusOK, map[string]any{
			"name":            "spaces/" + r.PathValue("space"),
			"title":           "Operations",
			"currentUserRole": f.spaceRole,
			"memberCount":     3,
		})
	})
	mux.HandleFunc("GET /api/spaces/{space}/members/{member}", func(w http.ResponseWriter, r *http.Request) {
		writeConfirmationTestJSON(w, http.StatusOK, map[string]any{
			"name": "spaces/" + r.PathValue("space") + "/members/" + r.PathValue("member"),
			"user": "users/" + r.PathValue("member"),
			"role": "USER",
		})
	})
	mux.HandleFunc("GET /api/spaces/{space}/members", func(w http.ResponseWriter, _ *http.Request) {
		writeConfirmationTestJSON(w, http.StatusOK, map[string]any{
			"spaceMembers": []any{
				map[string]any{"name": "spaces/ops/members/admin", "user": "users/admin", "role": "ADMIN"},
				map[string]any{"name": "spaces/ops/members/boss", "user": "users/boss", "role": "ADMIN"},
				map[string]any{"name": "spaces/ops/members/alice", "user": "users/alice", "role": "USER"},
			},
		})
	})
	mux.HandleFunc("PATCH /api/spaces/{space}/members/{member}", func(w http.ResponseWriter, r *http.Request) {
		f.patchMemberHits.Add(1)
		writeConfirmationTestJSON(w, http.StatusOK, map[string]any{
			"name": "spaces/" + r.PathValue("space") + "/members/" + r.PathValue("member"),
			"user": "users/" + r.PathValue("member"),
			"role": "ADMIN",
		})
	})
	return mux
}

func writeConfirmationTestJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func confirmationTestOperation(operationID, method, path string, parameters ...openAPIParameter) *openAPIOperation {
	return &openAPIOperation{
		OperationID: operationID,
		Method:      method,
		Path:        path,
		Parameters:  parameters,
	}
}

func confirmationStructured(t *testing.T, result *sdkmcp.CallToolResult) map[string]any {
	t.Helper()
	require.NotNil(t, result)
	require.False(t, result.IsError, confirmationResultText(result))
	structured, ok := result.StructuredContent.(map[string]any)
	require.True(t, ok, result.StructuredContent)
	return structured
}

func confirmationTextResult(t *testing.T, result *sdkmcp.CallToolResult) string {
	t.Helper()
	require.NotNil(t, result)
	return confirmationResultText(result)
}

func TestDestructiveDeletePreviewTokenIsOneTimeAndReplayDoesNotRepeat(t *testing.T) {
	ctx := context.Background()
	fake := newConfirmationFakeAPI()
	adapter := newAPIAdapter(fake.mux())
	operation := confirmationTestOperation(
		"MemoService_DeleteMemo", http.MethodDelete, "/api/memos/{memo}",
		openAPIParameter{Name: "memo", In: "path", Required: true, Schema: jsonSchema{"type": "string"}},
	)
	arguments := map[string]any{"memo": "memos/dup-cleanup"}

	previewResult, err := adapter.execute(ctx, operation, arguments, "Bearer admin-token")
	require.NoError(t, err)
	preview := confirmationStructured(t, previewResult)
	require.Equal(t, true, preview["confirmationRequired"])
	require.Equal(t, "preview", preview["status"])
	token, ok := preview["confirmationToken"].(string)
	require.True(t, ok)
	require.Contains(t, token, confirmationTokenPrefix)
	previewBody := preview["preview"].(map[string]any)
	counts := previewBody["counts"].(map[string]any)
	require.Equal(t, 1, counts["attachments"])
	require.Equal(t, int64(0), fake.deleteMemoHits.Load())

	confirmedArguments := map[string]any{"memo": "memos/dup-cleanup", confirmationTokenArgument: token}
	confirmedResult, err := adapter.execute(ctx, operation, confirmedArguments, "Bearer admin-token")
	require.NoError(t, err)
	confirmed := confirmationStructured(t, confirmedResult)
	confirmation := confirmed["confirmation"].(map[string]any)
	require.Equal(t, "executed", confirmation["status"])
	require.Equal(t, int64(1), fake.deleteMemoHits.Load())

	replayResult, err := adapter.execute(ctx, operation, confirmedArguments, "Bearer admin-token")
	require.NoError(t, err)
	replay := confirmationStructured(t, replayResult)
	replayConfirmation := replay["confirmation"].(map[string]any)
	require.Equal(t, true, replayConfirmation["idempotentReplay"])
	require.Equal(t, int64(1), fake.deleteMemoHits.Load(), "consuming the same token twice must not call delete again")
}

func TestConfirmationRejectsChangedPreviewTarget(t *testing.T) {
	ctx := context.Background()
	fake := newConfirmationFakeAPI()
	adapter := newAPIAdapter(fake.mux())
	operation := confirmationTestOperation(
		"MemoService_DeleteMemo", http.MethodDelete, "/api/memos/{memo}",
		openAPIParameter{Name: "memo", In: "path", Required: true, Schema: jsonSchema{"type": "string"}},
	)
	arguments := map[string]any{"memo": "memos/changed-after-preview"}
	preview := confirmationStructured(t, mustExecuteConfirmation(t, adapter, ctx, operation, arguments))
	token := preview["confirmationToken"].(string)

	fake.memoUpdatedAt = "2026-12-05T00:00:00Z"
	confirmedArguments := map[string]any{"memo": "memos/changed-after-preview", confirmationTokenArgument: token}
	result, err := adapter.execute(ctx, operation, confirmedArguments, "Bearer admin-token")
	require.NoError(t, err)
	require.True(t, result.IsError)
	require.Contains(t, confirmationTextResult(t, result), "previewed target")
	require.Equal(t, int64(0), fake.deleteMemoHits.Load())

	record, err := adapter.confirmations.ledger.Get(ctx, hashConfirmationToken(token))
	require.NoError(t, err)
	require.NotNil(t, record)
	require.Equal(t, confirmationStatusRejected, record.Status)
}

func TestConfirmationRejectsRevokedSpaceAdministrator(t *testing.T) {
	ctx := context.Background()
	fake := newConfirmationFakeAPI()
	adapter := newAPIAdapter(fake.mux())
	operation := confirmationTestOperation(
		"SpaceService_UpdateSpaceMember", http.MethodPatch, "/api/spaces/{space}/members/{member}",
		openAPIParameter{Name: "space", In: "path", Required: true, Schema: jsonSchema{"type": "string"}},
		openAPIParameter{Name: "member", In: "path", Required: true, Schema: jsonSchema{"type": "string"}},
	)
	arguments := map[string]any{
		"space":  "spaces/ops",
		"member": "spaces/ops/members/alice",
		"body":   map[string]any{"role": "ADMIN"},
	}
	preview := confirmationStructured(t, mustExecuteConfirmation(t, adapter, ctx, operation, arguments))
	token := preview["confirmationToken"].(string)

	// Another administrator demotes the previewing caller before confirmation.
	fake.spaceRole = "USER"
	confirmedArguments := map[string]any{
		"space":                   "spaces/ops",
		"member":                  "spaces/ops/members/alice",
		"body":                    map[string]any{"role": "ADMIN"},
		confirmationTokenArgument: token,
	}
	result, err := adapter.execute(ctx, operation, confirmedArguments, "Bearer admin-token")
	require.NoError(t, err)
	require.True(t, result.IsError)
	require.Contains(t, confirmationTextResult(t, result), "permissions changed")
	require.Equal(t, int64(0), fake.patchMemberHits.Load())
}

func TestBatchMembersPreviewConfirmAndReplay(t *testing.T) {
	ctx := context.Background()
	fake := newConfirmationFakeAPI()
	adapter := newAPIAdapter(fake.mux())
	arguments := map[string]any{
		"space": "spaces/ops",
		"updates": []any{
			map[string]any{"member": "alice", "role": "ADMIN"},
			map[string]any{"member": "bob", "role": "USER"},
		},
	}
	previewResult, err := adapter.executeBatchMembers(ctx, arguments, "Bearer admin-token")
	require.NoError(t, err)
	preview := confirmationStructured(t, previewResult)
	require.Equal(t, true, preview["confirmationRequired"])
	require.Equal(t, 2, preview["preview"].(map[string]any)["total"])
	token := preview["confirmationToken"].(string)
	require.Equal(t, int64(0), fake.patchMemberHits.Load())

	confirmed := mapsClone(arguments)
	confirmed[confirmationTokenArgument] = token
	result, err := adapter.executeBatchMembers(ctx, confirmed, "Bearer admin-token")
	require.NoError(t, err)
	report := confirmationStructured(t, result)
	require.Equal(t, 2, report["succeeded"])
	require.Equal(t, 0, report["failed"])
	require.Equal(t, int64(2), fake.patchMemberHits.Load())

	replay, err := adapter.executeBatchMembers(ctx, confirmed, "Bearer admin-token")
	require.NoError(t, err)
	replayStructured := confirmationStructured(t, replay)
	require.Equal(t, true, replayStructured["confirmation"].(map[string]any)["idempotentReplay"])
	require.Equal(t, int64(2), fake.patchMemberHits.Load())
}

func TestSQLiteConfirmationLedgerPersistsAndExpiresAcrossReopen(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ledger, err := newConfirmationLedger(dataDir)
	require.NoError(t, err)
	expired := &ConfirmationRecord{
		TokenHash:   "expired-hash",
		TokenPrefix: "mcpconf_expired",
		Action:      "delete_memo",
		Status:      confirmationStatusPending,
		CreatedAt:   time.Now().Add(-time.Hour),
		ExpiresAt:   time.Now().Add(-time.Minute),
	}
	valid := &ConfirmationRecord{
		TokenHash:   "valid-hash",
		TokenPrefix: "mcpconf_valid",
		Action:      "delete_memo",
		Status:      confirmationStatusPending,
		CreatedAt:   time.Now(),
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	require.NoError(t, ledger.Put(ctx, expired))
	require.NoError(t, ledger.Put(ctx, valid))
	require.NoError(t, ledger.Close())

	reopened, err := newConfirmationLedger(dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })

	gotExpired, err := reopened.Get(ctx, "expired-hash")
	require.NoError(t, err)
	require.NotNil(t, gotExpired)
	claimedExpired, err := reopened.ClaimPending(ctx, "expired-hash", time.Now())
	require.NoError(t, err)
	require.False(t, claimedExpired, "an expired confirmation must not become claimable after restart")

	claimedValid, err := reopened.ClaimPending(ctx, "valid-hash", time.Now())
	require.NoError(t, err)
	require.True(t, claimedValid)
	claimedAgain, err := reopened.ClaimPending(ctx, "valid-hash", time.Now())
	require.NoError(t, err)
	require.False(t, claimedAgain)
}

func TestMCPHTTPToolsCallAcceptsConfirmationTokenSchema(t *testing.T) {
	ctx := context.Background()
	fake := newConfirmationFakeAPI()
	mux := fake.mux()
	service, err := NewMCPService(&profile.Profile{Version: "test", Data: t.TempDir()}, mux)
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Close() })
	service.RegisterRoutes(mux)

	initializeMCP(t, mux)
	previewResponse := postMCP(t, mux, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "memo_delete_memo",
			"arguments": map[string]any{"memo": "memos/http-duplicate"},
		},
	})
	previewResult := previewResponse["result"].(map[string]any)
	require.NotEqual(t, true, previewResult["isError"], previewResult)
	preview := previewResult["structuredContent"].(map[string]any)
	token := preview["confirmationToken"].(string)

	confirmResponse := postMCP(t, mux, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "memo_delete_memo",
			"arguments": map[string]any{
				"memo":                    "memos/http-duplicate",
				confirmationTokenArgument: token,
			},
		},
	})
	confirmResult := confirmResponse["result"].(map[string]any)
	require.NotEqual(t, true, confirmResult["isError"], confirmResult)
	confirmed := confirmResult["structuredContent"].(map[string]any)
	require.Equal(t, "executed", confirmed["confirmation"].(map[string]any)["status"])
	require.Equal(t, int64(1), fake.deleteMemoHits.Load())
	_ = ctx
}

func mustExecuteConfirmation(t *testing.T, adapter *apiAdapter, ctx context.Context, operation *openAPIOperation, arguments map[string]any) *sdkmcp.CallToolResult {
	t.Helper()
	result, err := adapter.execute(ctx, operation, arguments, "Bearer admin-token")
	require.NoError(t, err)
	return result
}

func mapsClone(input map[string]any) map[string]any {
	output := make(map[string]any, len(input)+1)
	for key, value := range input {
		output[key] = value
	}
	return output
}

func TestConfirmationConcurrentDuplicateConfirmExecutesOnce(t *testing.T) {
	ctx := context.Background()
	fake := newConfirmationFakeAPI()
	adapter := newAPIAdapter(fake.mux())
	operation := confirmationTestOperation(
		"MemoService_DeleteMemo", http.MethodDelete, "/api/memos/{memo}",
		openAPIParameter{Name: "memo", In: "path", Required: true, Schema: jsonSchema{"type": "string"}},
	)
	arguments := map[string]any{"memo": "memos/concurrent-duplicate"}
	preview := confirmationStructured(t, mustExecuteConfirmation(t, adapter, ctx, operation, arguments))
	token := preview["confirmationToken"].(string)
	confirmedArguments := map[string]any{"memo": "memos/concurrent-duplicate", confirmationTokenArgument: token}

	var wg sync.WaitGroup
	results := make(chan *sdkmcp.CallToolResult, 2)
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := adapter.execute(ctx, operation, confirmedArguments, "Bearer admin-token")
			if err != nil {
				errs <- err
				return
			}
			results <- result
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	executions := 0
	replays := 0
	for result := range results {
		require.False(t, result.IsError, confirmationResultText(result))
		structured := confirmationStructured(t, result)
		metadata := structured["confirmation"].(map[string]any)
		if metadata["idempotentReplay"] == true {
			replays++
		} else {
			executions++
		}
	}
	require.Equal(t, 1, executions)
	require.Equal(t, 1, replays)
	require.Equal(t, int64(1), fake.deleteMemoHits.Load(), "concurrent confirmation must claim the token atomically")
}
