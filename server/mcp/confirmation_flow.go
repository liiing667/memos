package mcp

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pkg/errors"
)

// confirmationGateForOperation reports whether an OpenAPI-backed MCP tool is
// one of the dangerous operations that require a deterministic preview and a
// one-time confirmation token. Memo updates are gated only when they move the
// memo's Space placement; ordinary content edits retain their existing flow.
func confirmationGateForOperation(operation *openAPIOperation, arguments map[string]any) (confirmationGate, bool) {
	if operation == nil {
		return confirmationGate{}, false
	}
	toolName := toolNameFromOperationID(operation.OperationID)
	switch operation.OperationID {
	case "MemoService_DeleteMemo":
		return confirmationGate{Action: "delete_memo", ToolName: toolName, OperationID: operation.OperationID}, true
	case "AttachmentService_DeleteAttachment":
		return confirmationGate{Action: "delete_attachment", ToolName: toolName, OperationID: operation.OperationID}, true
	case "SpaceService_DeleteSpace":
		return confirmationGate{Action: "delete_space", ToolName: toolName, OperationID: operation.OperationID}, true
	case "SpaceService_UpdateSpaceMember":
		return confirmationGate{Action: "update_space_member", ToolName: toolName, OperationID: operation.OperationID}, true
	case "MemoService_UpdateMemo":
		if memoMoveRequested(arguments) {
			return confirmationGate{Action: "move_memo_to_space", ToolName: toolName, OperationID: operation.OperationID}, true
		}
	}
	return confirmationGate{}, false
}

func memoMoveRequested(arguments map[string]any) bool {
	if body, ok := arguments["body"].(map[string]any); ok {
		if _, exists := body["space"]; exists {
			return true
		}
	}
	if mask, ok := arguments["updateMask"].(string); ok {
		for _, path := range strings.Split(mask, ",") {
			if strings.TrimSpace(path) == "space" {
				return true
			}
		}
	}
	return false
}

// confirmationTokenSchemaProperty is added to every gated tool's input schema.
// The value is optional on the first call; a non-empty value selects the
// confirmation execution path.
func addConfirmationTokenSchema(schema jsonSchema) jsonSchema {
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		properties = map[string]any{}
		schema["properties"] = properties
	}
	properties[confirmationTokenArgument] = map[string]any{
		"type":        "string",
		"description": "One-time confirmation token returned by the deterministic preview. Repeat the same tool call with identical arguments and this token to execute the action. The token is consumed once and expires.",
	}
	return schema
}

func confirmationSchemaSupported(operationID string) bool {
	switch operationID {
	case "MemoService_DeleteMemo",
		"MemoService_UpdateMemo",
		"AttachmentService_DeleteAttachment",
		"SpaceService_DeleteSpace",
		"SpaceService_UpdateSpaceMember":
		return true
	default:
		return false
	}
}

// confirmationOutputSchema describes the two possible successful envelopes
// for a gated tool: the preview envelope and the original API result plus a
// confirmation receipt. additionalProperties keeps the underlying OpenAPI
// response fields valid while the protocol evolves.
func confirmationOutputSchema() jsonSchema {
	return jsonSchema{
		"type":        "object",
		"description": "Deterministic confirmation preview, or the executed API result augmented with a confirmation receipt.",
		"properties": map[string]any{
			"confirmationRequired": map[string]any{"type": "boolean"},
			"status":               map[string]any{"type": "string"},
			"confirmationToken":    map[string]any{"type": "string"},
			"tokenPrefix":          map[string]any{"type": "string"},
			"expiresAt":            map[string]any{"type": "string", "format": "date-time"},
			"ttlSeconds":           map[string]any{"type": "integer"},
			"action":               map[string]any{"type": "string"},
			"tool":                 map[string]any{"type": "string"},
			"operationId":          map[string]any{"type": "string"},
			"fingerprint":          map[string]any{"type": "string"},
			"preview":              map[string]any{"type": "object"},
			"instructions":         map[string]any{"type": "string"},
			"confirmation":         map[string]any{"type": "object"},
		},
		"additionalProperties": true,
	}
}

func confirmationToolDescription(operation *openAPIOperation) string {
	base := strings.TrimSpace(operation.Description)
	var instruction string
	switch operation.OperationID {
	case "MemoService_UpdateMemo":
		instruction = "\n\nConfirmation protocol: when this call moves a memo between Spaces by setting body.space (or updateMask=space), the first call without confirmationToken returns a deterministic preview and one-time token and does not update the memo. Repeat the identical call with confirmationToken to execute. Ordinary content/metadata updates without a Space placement change run immediately."
	case "MemoService_DeleteMemo", "AttachmentService_DeleteAttachment", "SpaceService_DeleteSpace", "SpaceService_UpdateSpaceMember":
		instruction = "\n\nConfirmation protocol: the first call without confirmationToken returns a deterministic preview and one-time token and does not mutate the resource. Repeat the identical call with confirmationToken to execute. The token is single-use, expires, and is rejected if the previewed target or caller permissions change."
	default:
		return base
	}
	return base + instruction
}

type targetInspection struct {
	Summary     map[string]any
	State       any
	Fingerprint string
}

func (a *apiAdapter) executeGated(
	ctx context.Context,
	gate confirmationGate,
	operation *openAPIOperation,
	arguments map[string]any,
	authorization string,
) (*sdkmcp.CallToolResult, error) {
	token, _ := arguments[confirmationTokenArgument].(string)
	if strings.TrimSpace(token) == "" {
		inspection, err := a.inspectConfirmationTarget(ctx, gate, arguments, authorization)
		if err != nil {
			return newToolErrorResult(err.Error()), nil
		}
		return a.issueConfirmation(ctx, gate, arguments, authorization, inspection), nil
	}
	return a.confirmStandard(ctx, gate, operation, arguments, strings.TrimSpace(token), authorization)
}

func (a *apiAdapter) issueConfirmation(
	ctx context.Context,
	gate confirmationGate,
	arguments map[string]any,
	authorization string,
	inspection *targetInspection,
) *sdkmcp.CallToolResult {
	_, actorKey, actorName := a.inspectActor(ctx, authorization)
	token, tokenHash, tokenPrefix, err := a.confirmations.newToken()
	if err != nil {
		return newToolErrorResult(err.Error())
	}
	now := a.confirmations.now()
	ttl := a.confirmations.ttl
	previewJSON, _ := json.Marshal(inspection.Summary)
	snapshotJSON, _ := json.Marshal(inspection.State)
	record := &ConfirmationRecord{
		TokenHash:          tokenHash,
		TokenPrefix:        tokenPrefix,
		Action:             gate.Action,
		ToolName:           gate.ToolName,
		OperationID:        gate.OperationID,
		ArgumentsCanonical: canonicalConfirmationArguments(arguments),
		ActorKey:           actorKey,
		ActorName:          actorName,
		PreviewJSON:        string(previewJSON),
		Fingerprint:        inspection.Fingerprint,
		SnapshotJSON:       string(snapshotJSON),
		Status:             confirmationStatusPending,
		CreatedAt:          now,
		ExpiresAt:          now.Add(ttl),
	}
	if err := a.confirmations.ledger.Put(ctx, record); err != nil {
		return newToolErrorResult(err.Error())
	}
	payload := map[string]any{
		"confirmationRequired": true,
		"status":               "preview",
		"confirmationToken":    token,
		"tokenPrefix":          tokenPrefix,
		"expiresAt":            record.ExpiresAt.Format(time.RFC3339Nano),
		"ttlSeconds":           int64(ttl.Seconds()),
		"action":               gate.Action,
		"tool":                 gate.ToolName,
		"operationId":          gate.OperationID,
		"fingerprint":          inspection.Fingerprint,
		"preview":              inspection.Summary,
		"instructions": "Review the deterministic preview. To execute, call the same MCP tool again with exactly the same arguments and add \"" +
			confirmationTokenArgument + "\" = \"" + token + "\". The token is single-use; if the target or caller permissions change before confirmation, the request is rejected.",
	}
	result, err := newStructuredToolResult(payload)
	if err != nil {
		return newToolErrorResult(err.Error())
	}
	return result
}

func (a *apiAdapter) confirmStandard(
	ctx context.Context,
	gate confirmationGate,
	operation *openAPIOperation,
	arguments map[string]any,
	token string,
	authorization string,
) (*sdkmcp.CallToolResult, error) {
	tokenHash := hashConfirmationToken(token)
	record, err := a.confirmations.ledger.Get(ctx, tokenHash)
	if err != nil {
		return newToolErrorResult(err.Error()), nil
	}
	if record == nil {
		return newToolErrorResult("confirmation token is unknown or has already been removed; request a new preview"), nil
	}
	if record.Action != gate.Action || record.OperationID != gate.OperationID {
		return newToolErrorResult("confirmation token does not match this operation; request a new preview"), nil
	}
	if record.ArgumentsCanonical != canonicalConfirmationArguments(arguments) {
		return newToolErrorResult("confirmation token is bound to different arguments; repeat the previewed call exactly"), nil
	}
	_, actorKey, _ := a.inspectActor(ctx, authorization)
	if record.ActorKey != actorKey {
		return newToolErrorResult("confirmation token belongs to a different authenticated caller"), nil
	}

	switch record.Status {
	case confirmationStatusExecuted:
		return replayConfirmationRecord(record), nil
	case confirmationStatusFailed:
		return newToolErrorResult(confirmationFailureMessage(record)), nil
	case confirmationStatusExpired:
		return newToolErrorResult("confirmation token has expired; request a new preview"), nil
	case confirmationStatusRejected:
		return newToolErrorResult(confirmationFailureMessage(record)), nil
	case confirmationStatusExecuting:
		return a.waitForConfirmation(ctx, tokenHash), nil
	}

	now := a.confirmations.now()
	if !record.ExpiresAt.After(now) {
		_ = a.confirmations.ledger.SetStatus(ctx, tokenHash, confirmationStatusExpired, "confirmation expired before execution", "")
		return newToolErrorResult("confirmation token has expired; request a new preview"), nil
	}

	inspection, err := a.inspectConfirmationTarget(ctx, gate, arguments, authorization)
	if err != nil {
		_ = a.confirmations.ledger.SetStatus(ctx, tokenHash, confirmationStatusRejected, err.Error(), "")
		return newToolErrorResult(err.Error()), nil
	}
	if inspection.Fingerprint != record.Fingerprint {
		message := "confirmation rejected because the previewed target, related state, or caller permissions changed; request a new preview"
		_ = a.confirmations.ledger.SetStatus(ctx, tokenHash, confirmationStatusRejected, message, "")
		return newToolErrorResult(message), nil
	}

	claimed, err := a.confirmations.ledger.ClaimPending(ctx, tokenHash, now)
	if err != nil {
		return newToolErrorResult(err.Error()), nil
	}
	if !claimed {
		return a.waitForConfirmation(ctx, tokenHash), nil
	}

	result, err := a.executeForward(ctx, operation, arguments, authorization)
	if err != nil {
		message := err.Error()
		_ = a.confirmations.ledger.SetStatus(ctx, tokenHash, confirmationStatusFailed, message, "")
		return newToolErrorResult(message), nil
	}
	if result.IsError {
		message := confirmationResultText(result)
		_ = a.confirmations.ledger.SetStatus(ctx, tokenHash, confirmationStatusFailed, message, "")
		return result, nil
	}
	structured, _ := result.StructuredContent.(map[string]any)
	combined := withConfirmationMetadata(structured, record, false)
	resultJSON, _ := json.Marshal(combined)
	if err := a.confirmations.ledger.SetStatus(ctx, tokenHash, confirmationStatusExecuted, "", string(resultJSON)); err != nil {
		return newToolErrorResult(err.Error()), nil
	}
	return newStructuredToolResult(combined)
}

func (a *apiAdapter) waitForConfirmation(ctx context.Context, tokenHash string) *sdkmcp.CallToolResult {
	deadline := time.Now().Add(confirmationWaitTimeout)
	for time.Now().Before(deadline) {
		record, err := a.confirmations.ledger.Get(ctx, tokenHash)
		if err != nil {
			return newToolErrorResult(err.Error())
		}
		if record != nil {
			switch record.Status {
			case confirmationStatusExecuted:
				return replayConfirmationRecord(record)
			case confirmationStatusFailed, confirmationStatusRejected, confirmationStatusExpired:
				return newToolErrorResult(confirmationFailureMessage(record))
			}
		}
		select {
		case <-ctx.Done():
			return newToolErrorResult(ctx.Err().Error())
		case <-time.After(confirmationWaitInterval):
		}
	}
	return newToolErrorResult("confirmation is still being processed; retry the same token to read the idempotent result")
}

func replayConfirmationRecord(record *ConfirmationRecord) *sdkmcp.CallToolResult {
	if record.Status == confirmationStatusExecuted && record.ResultJSON != "" {
		var outcome map[string]any
		if err := json.Unmarshal([]byte(record.ResultJSON), &outcome); err == nil {
			if confirmation, ok := outcome["confirmation"].(map[string]any); ok {
				confirmation["idempotentReplay"] = true
			}
			result, err := newStructuredToolResult(outcome)
			if err == nil {
				return result
			}
		}
	}
	if record.Status == confirmationStatusFailed || record.Status == confirmationStatusRejected {
		return newToolErrorResult(confirmationFailureMessage(record))
	}
	return newToolErrorResult("confirmation token has already been consumed")
}

func confirmationFailureMessage(record *ConfirmationRecord) string {
	if record.Error != "" {
		return record.Error
	}
	return "confirmation was rejected; request a new preview"
}

func confirmationResultText(result *sdkmcp.CallToolResult) string {
	if result == nil {
		return "confirmation execution failed"
	}
	for _, content := range result.Content {
		if text, ok := content.(*sdkmcp.TextContent); ok && text.Text != "" {
			return text.Text
		}
	}
	return "confirmation execution failed"
}

func withConfirmationMetadata(structured map[string]any, record *ConfirmationRecord, replay bool) map[string]any {
	outcome := maps.Clone(structured)
	if outcome == nil {
		outcome = map[string]any{}
	}
	metadata := map[string]any{
		"status":                  string(confirmationStatusExecuted),
		"action":                  record.Action,
		"confirmationTokenPrefix": record.TokenPrefix,
		"idempotentReplay":        replay,
		"expiresAt":               record.ExpiresAt.Format(time.RFC3339Nano),
	}
	if record.ConsumedAt != nil {
		metadata["consumedAt"] = record.ConsumedAt.Format(time.RFC3339Nano)
	}
	outcome["confirmation"] = metadata
	return outcome
}

func (a *apiAdapter) inspectActor(ctx context.Context, authorization string) (map[string]any, string, string) {
	operation := &openAPIOperation{
		OperationID: "AuthService_GetCurrentUser",
		Method:      http.MethodGet,
		Path:        "/api/auth/me",
	}
	code, value, err := a.fetchOperationJSON(ctx, operation, map[string]any{}, authorization)
	if err == nil && code == http.StatusOK {
		if user := apiObject(apiObject(value)["user"]); user != nil {
			name, _ := user["name"].(string)
			if name == "" {
				name, _ = user["username"].(string)
			}
			if name != "" {
				return user, "user:" + name, name
			}
		}
	}
	key := "authorization:" + hashConfirmationToken(authorization)
	return map[string]any{"authentication": "unresolved"}, key, ""
}

func (a *apiAdapter) fetchOperationJSON(
	ctx context.Context,
	operation *openAPIOperation,
	arguments map[string]any,
	authorization string,
) (int, any, error) {
	request, err := buildAPIRequest(ctx, operation, arguments, authorization)
	if err != nil {
		return 0, nil, err
	}
	recorder := httptest.NewRecorder()
	a.handler.ServeHTTP(recorder, request)
	value, err := decodeJSONValue(recorder.Body.Bytes())
	if err != nil {
		return recorder.Code, nil, err
	}
	return recorder.Code, value, nil
}

func apiObject(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func apiObjectList(value any, key string) []any {
	object := apiObject(value)
	if object == nil {
		return nil
	}
	items, _ := object[key].([]any)
	return items
}

func requireAPIOK(code int, value any) error {
	if code >= http.StatusOK && code < http.StatusMultipleChoices {
		return nil
	}
	return errors.New(apiErrorMessage(code, value))
}

func memoGetOperation() *openAPIOperation {
	return &openAPIOperation{
		OperationID: "MemoService_GetMemo",
		Method:      http.MethodGet,
		Path:        "/api/memos/{memo}",
		Parameters:  []openAPIParameter{{Name: "memo", In: "path", Required: true, Schema: jsonSchema{"type": "string"}}},
	}
}

func memoAttachmentsOperation() *openAPIOperation {
	return &openAPIOperation{
		OperationID: "MemoService_ListMemoAttachments",
		Method:      http.MethodGet,
		Path:        "/api/memos/{memo}/attachments",
		Parameters:  []openAPIParameter{{Name: "memo", In: "path", Required: true, Schema: jsonSchema{"type": "string"}}},
	}
}

func memoListOperation() *openAPIOperation {
	return &openAPIOperation{
		OperationID: "MemoService_ListMemos",
		Method:      http.MethodGet,
		Path:        "/api/memos",
		Parameters: []openAPIParameter{
			{Name: "filter", In: "query", Schema: jsonSchema{"type": "string"}},
			{Name: "pageSize", In: "query", Schema: jsonSchema{"type": "integer"}},
		},
	}
}

func spaceGetOperation() *openAPIOperation {
	return &openAPIOperation{
		OperationID: "SpaceService_GetSpace",
		Method:      http.MethodGet,
		Path:        "/api/spaces/{space}",
		Parameters:  []openAPIParameter{{Name: "space", In: "path", Required: true, Schema: jsonSchema{"type": "string"}}},
	}
}

func spaceMembersListOperation() *openAPIOperation {
	return &openAPIOperation{
		OperationID: "SpaceService_ListSpaceMembers",
		Method:      http.MethodGet,
		Path:        "/api/spaces/{space}/members",
		Parameters: []openAPIParameter{
			{Name: "space", In: "path", Required: true, Schema: jsonSchema{"type": "string"}},
			{Name: "pageSize", In: "query", Schema: jsonSchema{"type": "integer"}},
		},
	}
}

func spaceMemberGetOperation() *openAPIOperation {
	return &openAPIOperation{
		OperationID: "SpaceService_GetSpaceMember",
		Method:      http.MethodGet,
		Path:        "/api/spaces/{space}/members/{member}",
		Parameters: []openAPIParameter{
			{Name: "space", In: "path", Required: true, Schema: jsonSchema{"type": "string"}},
			{Name: "member", In: "path", Required: true, Schema: jsonSchema{"type": "string"}},
		},
	}
}

func attachmentGetOperation() *openAPIOperation {
	return &openAPIOperation{
		OperationID: "AttachmentService_GetAttachment",
		Method:      http.MethodGet,
		Path:        "/api/attachments/{attachment}",
		Parameters:  []openAPIParameter{{Name: "attachment", In: "path", Required: true, Schema: jsonSchema{"type": "string"}}},
	}
}

func memoTitle(memo map[string]any) string {
	if snippet, ok := memo["snippet"].(string); ok && strings.TrimSpace(snippet) != "" {
		return strings.SplitN(strings.TrimSpace(snippet), "\n", 2)[0]
	}
	if content, ok := memo["content"].(string); ok {
		line := strings.TrimSpace(strings.SplitN(content, "\n", 2)[0])
		return strings.TrimPrefix(line, "# ")
	}
	name, _ := memo["name"].(string)
	return name
}

func summarizeAttachments(items []any) []map[string]any {
	result := make([]map[string]any, 0, len(items))
	for _, raw := range items {
		item := apiObject(raw)
		if item == nil {
			continue
		}
		result = append(result, map[string]any{
			"name":     item["name"],
			"filename": item["filename"],
			"type":     item["type"],
			"size":     item["size"],
		})
	}
	return result
}

func summarizeMemos(items []any) []map[string]any {
	result := make([]map[string]any, 0, len(items))
	for _, raw := range items {
		item := apiObject(raw)
		if item == nil {
			continue
		}
		result = append(result, map[string]any{
			"name":       item["name"],
			"title":      memoTitle(item),
			"updateTime": item["updateTime"],
		})
	}
	return result
}

func summarizeMembers(items []any) []map[string]any {
	result := make([]map[string]any, 0, len(items))
	for _, raw := range items {
		item := apiObject(raw)
		if item == nil {
			continue
		}
		result = append(result, map[string]any{
			"name": item["name"],
			"user": item["user"],
			"role": item["role"],
		})
	}
	return result
}

func memberAdminCount(members []any) int {
	count := 0
	for _, raw := range members {
		if apiObject(raw)["role"] == "ADMIN" {
			count++
		}
	}
	return count
}
