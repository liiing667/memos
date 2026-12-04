package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/usememos/memos/internal/profile"
	"github.com/usememos/memos/server/api"
	"github.com/usememos/memos/server/auth"
	"github.com/usememos/memos/store"
	"github.com/usememos/memos/store/db"
)

type contractE2EEnv struct {
	t       *testing.T
	root    *http.ServeMux
	mcp     *MCPService
	store   *store.Store
	profile *profile.Profile
	secret  string
	tokens  map[string]string
	nextID  int
}

func newContractE2EEnv(t *testing.T, dataDir, ttl string, createUsers bool) *contractE2EEnv {
	t.Helper()
	if ttl != "" {
		t.Setenv("MEMOS_MCP_CONFIRMATION_TTL", ttl)
	}
	ctx := context.Background()
	prof := &profile.Profile{
		Version: "contract-e2e",
		Driver:  "sqlite",
		Data:    dataDir,
		DSN:     filepath.Join(dataDir, "memos-contract.db"),
	}
	driver, err := db.NewDBDriver(prof)
	require.NoError(t, err)
	st := store.New(driver, prof)
	require.NoError(t, st.Migrate(ctx))

	const secret = "contract-e2e-secret"
	users := []struct {
		username string
		role     store.Role
		password string
	}{
		{"admin", store.RoleAdmin, "admin-password-123"},
		{"boss", store.RoleAdmin, "boss-password-123"},
		{"member", store.RoleUser, "member-password-123"},
	}
	tokens := map[string]string{}
	for _, userSpec := range users {
		var user *store.User
		if createUsers {
			hash, hashErr := bcrypt.GenerateFromPassword([]byte(userSpec.password), bcrypt.DefaultCost)
			require.NoError(t, hashErr)
			user, err = st.CreateUser(ctx, &store.User{
				Username:     userSpec.username,
				Role:         userSpec.role,
				RowStatus:    store.Normal,
				Email:        userSpec.username + "@example.com",
				PasswordHash: string(hash),
			})
			require.NoError(t, err)
		} else {
			username := userSpec.username
			user, err = st.GetUser(ctx, &store.FindUser{Username: &username})
			require.NoError(t, err)
			require.NotNil(t, user)
		}
		token, _, tokenErr := auth.GenerateAccessTokenV2(user.ID, user.Username, string(user.Role), string(user.RowStatus), user.PasswordHash, []byte(secret))
		require.NoError(t, tokenErr)
		tokens[userSpec.username] = token
	}

	apiService := api.NewAPIService(secret, prof, st)
	apiHandler, err := apiService.NewHandler(ctx)
	require.NoError(t, err)
	root := http.NewServeMux()
	root.Handle("/", apiHandler)
	mcpService, err := NewMCPService(prof, apiHandler)
	require.NoError(t, err)
	mcpService.RegisterRoutes(root)
	initializeMCP(t, root)

	return &contractE2EEnv{t: t, root: root, mcp: mcpService, store: st, profile: prof, secret: secret, tokens: tokens}
}

func (e *contractE2EEnv) close() {
	_ = e.mcp.Close()
	_ = e.store.Close()
}

func (e *contractE2EEnv) mcpCall(token, tool string, arguments map[string]any) map[string]any {
	e.t.Helper()
	e.nextID++
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      e.nextID,
		"method":  "tools/call",
		"params":  map[string]any{"name": tool, "arguments": arguments},
	}
	data, err := json.Marshal(payload)
	require.NoError(e.t, err)
	request := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	e.root.ServeHTTP(recorder, request)
	require.Equal(e.t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response map[string]any
	require.NoError(e.t, json.Unmarshal(recorder.Body.Bytes(), &response))
	if rpcError, ok := response["error"]; ok {
		e.t.Fatalf("JSON-RPC error calling %s: %v", tool, rpcError)
	}
	result, ok := response["result"].(map[string]any)
	require.True(e.t, ok)
	if result["isError"] == true {
		return map[string]any{"__toolError__": mcpResultText(result), "__result__": result}
	}
	structured, ok := result["structuredContent"].(map[string]any)
	if !ok {
		text := mcpResultText(result)
		require.NoError(e.t, json.Unmarshal([]byte(text), &structured))
	}
	return structured
}

func mcpResultText(result map[string]any) string {
	blocks, _ := result["content"].([]any)
	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if !ok || block["type"] != "text" {
			continue
		}
		if text, ok := block["text"].(string); ok {
			return text
		}
	}
	return ""
}

func (e *contractE2EEnv) restCall(token, method, path string, body any) (int, map[string]any) {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		require.NoError(e.t, err)
		reader = bytes.NewReader(data)
	}
	request := httptest.NewRequest(method, path, reader)
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	e.root.ServeHTTP(recorder, request)
	var response map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &response)
	return recorder.Code, response
}

func contractToken(t *testing.T, preview map[string]any, action string) string {
	t.Helper()
	require.Equal(t, true, preview["confirmationRequired"], preview)
	require.Equal(t, "preview", preview["status"], preview)
	require.Equal(t, action, preview["action"], preview)
	token, ok := preview["confirmationToken"].(string)
	require.True(t, ok, preview)
	require.Contains(t, token, confirmationTokenPrefix)
	return token
}

func TestMCPConfirmationContractE2E(t *testing.T) {
	dataDir := t.TempDir()
	env := newContractE2EEnv(t, dataDir, "2s", true)
	t.Cleanup(env.close)
	run := fmt.Sprintf("%x", time.Now().UnixNano())[len(fmt.Sprintf("%x", time.Now().UnixNano()))-8:]
	admin := env.tokens["admin"]
	boss := env.tokens["boss"]
	member := env.tokens["member"]

	// 1. Duplicate memo plus attached file: preview does not execute; the
	// first confirmation executes; a second client's replay is idempotent and
	// every read path observes the same deleted terminal state.
	dupUID := "dup" + run
	attachmentUID := "att" + run
	dupMemo := env.mcpCall(admin, "memo_create_memo", map[string]any{
		"memoId": dupUID,
		"body":   map[string]any{"content": "Duplicate cleanup target " + run, "visibility": "PRIVATE"},
	})
	dupName := dupMemo["name"].(string)
	attachment := env.mcpCall(admin, "attachment_create_attachment", map[string]any{
		"attachmentId": attachmentUID,
		"body": map[string]any{
			"filename": "duplicate-evidence.txt",
			"type":     "text/plain",
			"content":  base64.StdEncoding.EncodeToString([]byte("associated attachment bytes\n")),
			"memo":     dupName,
		},
	})
	attachmentName := attachment["name"].(string)
	preview := env.mcpCall(admin, "memo_delete_memo", map[string]any{"memo": dupName})
	deleteToken := contractToken(t, preview, "delete_memo")
	require.GreaterOrEqual(t, preview["preview"].(map[string]any)["counts"].(map[string]any)["attachments"].(float64), float64(1))
	status, before := env.restCall(admin, http.MethodGet, "/api/memos/"+dupUID, nil)
	require.Equal(t, http.StatusOK, status, before)
	attachments := env.mcpCall(admin, "memo_list_memo_attachments", map[string]any{"memo": dupName})
	require.Len(t, attachments["attachments"].([]any), 1)

	confirmed := env.mcpCall(admin, "memo_delete_memo", map[string]any{"memo": dupName, confirmationTokenArgument: deleteToken})
	require.Equal(t, "executed", confirmed["confirmation"].(map[string]any)["status"])
	replay := env.mcpCall(admin, "memo_delete_memo", map[string]any{"memo": dupName, confirmationTokenArgument: deleteToken})
	require.Equal(t, true, replay["confirmation"].(map[string]any)["idempotentReplay"])

	memoStatus, memoBody := env.restCall(admin, http.MethodGet, "/api/memos/"+dupUID, nil)
	attachmentStatus, attachmentBody := env.restCall(admin, http.MethodGet, "/api/attachments/"+attachmentUID, nil)
	memoRead := env.mcpCall(admin, "memo_get_memo", map[string]any{"memo": dupName})
	attachmentRead := env.mcpCall(admin, "attachment_get_attachment", map[string]any{"attachment": attachmentName})
	require.Equal(t, http.StatusNotFound, memoStatus, memoBody)
	require.Equal(t, http.StatusNotFound, attachmentStatus, attachmentBody)
	require.Contains(t, memoRead["__toolError__"].(string), "not found")
	require.Contains(t, attachmentRead["__toolError__"].(string), "not found")
	t.Logf("R9_CONTRACT_DELETE terminal memo=%d attachment=%d replay=%v", memoStatus, attachmentStatus, replay["confirmation"])

	// 2. Editing the target after its preview invalidates the old token.
	changedUID := "chg" + run
	changed := env.mcpCall(admin, "memo_create_memo", map[string]any{
		"memoId": changedUID,
		"body":   map[string]any{"content": "Before preview " + run, "visibility": "PRIVATE"},
	})
	changedName := changed["name"].(string)
	changedPreview := env.mcpCall(admin, "memo_delete_memo", map[string]any{"memo": changedName})
	changedToken := contractToken(t, changedPreview, "delete_memo")
	editStatus, editBody := env.restCall(admin, http.MethodPatch, "/api/memos/"+changedUID+"?updateMask=content", map[string]any{"content": "Edited after preview " + run})
	require.Equal(t, http.StatusOK, editStatus, editBody)
	stale := env.mcpCall(admin, "memo_delete_memo", map[string]any{"memo": changedName, confirmationTokenArgument: changedToken})
	require.Contains(t, stale["__toolError__"].(string), "previewed target")
	changedStatus, changedAfter := env.restCall(admin, http.MethodGet, "/api/memos/"+changedUID, nil)
	require.Equal(t, http.StatusOK, changedStatus, changedAfter)
	require.Contains(t, changedAfter["content"].(string), "Edited after preview")

	// 3. Moving a memo into a Space requires the same two-phase token.
	cleanSpaceID := "clean" + run
	cleanSpace := env.mcpCall(admin, "space_create_space", map[string]any{
		"spaceId": cleanSpaceID,
		"body":    map[string]any{"title": "Cleanup Space"},
	})
	cleanSpaceName := cleanSpace["name"].(string)
	moveUID := "mov" + run
	moveMemo := env.mcpCall(admin, "memo_create_memo", map[string]any{
		"memoId": moveUID,
		"body":   map[string]any{"content": "Move me " + run, "visibility": "PUBLIC"},
	})
	moveName := moveMemo["name"].(string)
	moveArgs := map[string]any{"memo": moveName, "updateMask": "space", "body": map[string]any{"space": cleanSpaceName}}
	movePreview := env.mcpCall(admin, "memo_update_memo", moveArgs)
	moveToken := contractToken(t, movePreview, "move_memo_to_space")
	require.Equal(t, cleanSpaceName, movePreview["preview"].(map[string]any)["targetName"])
	moveConfirmed := env.mcpCall(admin, "memo_update_memo", map[string]any{
		"memo": moveName, "updateMask": "space", "body": map[string]any{"space": cleanSpaceName},
		confirmationTokenArgument: moveToken,
	})
	require.Equal(t, cleanSpaceName, moveConfirmed["space"])
	moveReadBySecondClient := env.mcpCall(admin, "memo_get_memo", map[string]any{"memo": moveName})
	require.Equal(t, cleanSpaceName, moveReadBySecondClient["space"])
	t.Logf("R9_CONTRACT_MOVE terminal space=%s", moveReadBySecondClient["space"])

	// 4. A permission revocation between preview and confirmation rejects the
	// old member-role token; a confirmed batch then converges all clients.
	govSpaceID := "gov" + run
	govSpace := env.mcpCall(admin, "space_create_space", map[string]any{
		"spaceId": govSpaceID,
		"body":    map[string]any{"title": "Governance"},
	})
	govName := govSpace["name"].(string)
	env.mcpCall(admin, "space_create_space_invitation", map[string]any{
		"space": govName, "body": map[string]any{"invitee": "users/boss", "role": "ADMIN"},
	})
	env.mcpCall(admin, "space_create_space_invitation", map[string]any{
		"space": govName, "body": map[string]any{"invitee": "users/member", "role": "USER"},
	})
	env.mcpCall(boss, "space_accept_space_invitation", map[string]any{"space": govName, "invitation": govName + "/invitations/boss"})
	env.mcpCall(member, "space_accept_space_invitation", map[string]any{"space": govName, "invitation": govName + "/invitations/member"})

	memberChangeArgs := map[string]any{
		"space":  govName,
		"member": govName + "/members/member",
		"body":   map[string]any{"role": "ADMIN"},
	}
	permissionPreview := env.mcpCall(admin, "space_update_space_member", memberChangeArgs)
	permissionToken := contractToken(t, permissionPreview, "update_space_member")
	demoteStatus, demoteBody := env.restCall(boss, http.MethodPatch, "/api/spaces/"+govSpaceID+"/members/admin?updateMask=role", map[string]any{"role": "USER"})
	require.Equal(t, http.StatusOK, demoteStatus, demoteBody)
	require.Equal(t, "USER", demoteBody["role"])
	permissionRejected := env.mcpCall(admin, "space_update_space_member", map[string]any{
		"space": govName, "member": govName + "/members/member", "body": map[string]any{"role": "ADMIN"},
		confirmationTokenArgument: permissionToken,
	})
	require.Contains(t, permissionRejected["__toolError__"].(string), "permissions changed")
	membersAfterRejection := env.mcpCall(boss, "space_list_space_members", map[string]any{"space": govName, "pageSize": 100})
	rolesAfterRejection := memberRolesByUser(t, membersAfterRejection)
	require.Equal(t, "USER", rolesAfterRejection["users/member"])

	batchArgs := map[string]any{
		"space": govName,
		"updates": []any{
			map[string]any{"member": "member", "role": "ADMIN"},
			map[string]any{"member": "admin", "role": "ADMIN"},
		},
	}
	batchPreview := env.mcpCall(boss, "space_batch_update_members", batchArgs)
	batchToken := contractToken(t, batchPreview, "batch_update_space_members")
	batchConfirmed := env.mcpCall(boss, "space_batch_update_members", map[string]any{
		"space": govName, "updates": batchArgs["updates"], confirmationTokenArgument: batchToken,
	})
	t.Logf("R9_CONTRACT_BATCH_CONFIRMED %#v", batchConfirmed)
	require.Equal(t, float64(2), batchConfirmed["succeeded"])
	require.Equal(t, float64(0), batchConfirmed["failed"])
	batchReplay := env.mcpCall(boss, "space_batch_update_members", map[string]any{
		"space": govName, "updates": batchArgs["updates"], confirmationTokenArgument: batchToken,
	})
	require.Equal(t, true, batchReplay["confirmation"].(map[string]any)["idempotentReplay"])
	finalMembers := env.mcpCall(admin, "space_list_space_members", map[string]any{"space": govName, "pageSize": 100})
	finalRoles := memberRolesByUser(t, finalMembers)
	require.Equal(t, "ADMIN", finalRoles["users/member"])
	require.Equal(t, "ADMIN", finalRoles["users/admin"])
	require.Equal(t, "ADMIN", finalRoles["users/boss"])
	t.Logf("R9_CONTRACT_BATCH finalRoles=%v replay=%v", finalRoles, batchReplay["confirmation"])

	// 5. Restart the MCP ledger/store with the same data directory. An expired
	// preview token must not become usable after the process restart.
	expiryUID := "exp" + run
	expiryMemo := env.mcpCall(admin, "memo_create_memo", map[string]any{
		"memoId": expiryUID,
		"body":   map[string]any{"content": "Expiry restart target " + run, "visibility": "PRIVATE"},
	})
	expiryName := expiryMemo["name"].(string)
	expiryPreview := env.mcpCall(admin, "memo_delete_memo", map[string]any{"memo": expiryName})
	expiryToken := contractToken(t, expiryPreview, "delete_memo")
	time.Sleep(2100 * time.Millisecond)
	env.close()

	restarted := newContractE2EEnv(t, dataDir, "2s", false)
	t.Cleanup(restarted.close)
	expiredAfterRestart := restarted.mcpCall(restarted.tokens["admin"], "memo_delete_memo", map[string]any{
		"memo": expiryName, confirmationTokenArgument: expiryToken,
	})
	require.Contains(t, expiredAfterRestart["__toolError__"].(string), "expired")
	expiryStatus, expiryBody := restarted.restCall(restarted.tokens["admin"], http.MethodGet, "/api/memos/"+expiryUID, nil)
	require.Equal(t, http.StatusOK, expiryStatus, expiryBody)
	t.Logf("R9_CONTRACT_RESTART_EXPIRED rejected=%q memoStatus=%d", expiredAfterRestart["__toolError__"], expiryStatus)
}

func memberRolesByUser(t *testing.T, response map[string]any) map[string]string {
	t.Helper()
	rawMembers, ok := response["spaceMembers"].([]any)
	require.True(t, ok, response)
	roles := map[string]string{}
	for _, raw := range rawMembers {
		member, ok := raw.(map[string]any)
		require.True(t, ok)
		user, _ := member["user"].(string)
		role, _ := member["role"].(string)
		roles[user] = role
	}
	return roles
}
