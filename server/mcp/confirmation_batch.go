package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

var batchMembersInputSchema = addConfirmationTokenSchema(jsonSchema{
	"type": "object",
	"properties": map[string]any{
		"space": map[string]any{
			"type":        "string",
			"description": "Space resource name (spaces/{space}) or bare Space UID.",
		},
		"updates": map[string]any{
			"type":        "array",
			"minItems":    1,
			"maxItems":    100,
			"description": "Members whose roles should be changed in this one confirmed batch.",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"member": map[string]any{
						"type":        "string",
						"description": "Space member resource name (spaces/{space}/members/{username}) or bare username.",
					},
					"role": map[string]any{
						"type":        "string",
						"enum":        []string{"ADMIN", "USER"},
						"description": "New Space role.",
					},
				},
				"required":             []string{"member", "role"},
				"additionalProperties": false,
			},
		},
	},
	"required":             []string{"space", "updates"},
	"additionalProperties": false,
})

func newBatchMembersTool() *sdkmcp.Tool {
	return &sdkmcp.Tool{
		Meta: sdkmcp.Meta{
			"custom": true,
			"kind":   "batch-space-member-role-update",
		},
		Name:        "space_batch_update_members",
		Title:       "Space Batch Update Members",
		Description: "Preview and confirm a batch of Space member role changes. The first call returns a deterministic per-member preview and one-time confirmation token without changing membership. Repeat with the same arguments and confirmationToken to execute the batch through the existing Space API.",
		InputSchema: batchMembersInputSchema,
		OutputSchema: jsonSchema{
			"type": "object",
			"properties": map[string]any{
				"space":        map[string]any{"type": "string"},
				"total":        map[string]any{"type": "integer"},
				"succeeded":    map[string]any{"type": "integer"},
				"failed":       map[string]any{"type": "integer"},
				"results":      map[string]any{"type": "array"},
				"confirmation": map[string]any{"type": "object"},
			},
		},
		Annotations: func() *sdkmcp.ToolAnnotations {
			destructive := true
			openWorld := false
			return &sdkmcp.ToolAnnotations{
				ReadOnlyHint:    false,
				DestructiveHint: &destructive,
				IdempotentHint:  false,
				OpenWorldHint:   &openWorld,
			}
		}(),
	}
}

func newBatchMembersToolHandler(adapter *apiAdapter) sdkmcp.ToolHandler {
	return func(ctx context.Context, request *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		arguments := map[string]any{}
		if request.Params != nil && len(request.Params.Arguments) > 0 {
			if err := json.Unmarshal(request.Params.Arguments, &arguments); err != nil {
				return newToolErrorResult(err.Error()), nil
			}
		}
		if err := validateToolArguments(batchMembersInputSchema, arguments); err != nil {
			return newToolErrorResult(err.Error()), nil
		}
		authorization := ""
		if request.Extra != nil {
			authorization = request.Extra.Header.Get("Authorization")
		}
		return adapter.executeBatchMembers(ctx, arguments, authorization)
	}
}

type batchMemberChange struct {
	Member string
	Role   string
}

func (a *apiAdapter) executeBatchMembers(ctx context.Context, arguments map[string]any, authorization string) (*sdkmcp.CallToolResult, error) {
	token, _ := arguments[confirmationTokenArgument].(string)
	gate := confirmationGate{
		Action:      "batch_update_space_members",
		ToolName:    "space_batch_update_members",
		OperationID: "MCP_SpaceService_BatchUpdateSpaceMembers",
	}
	if token == "" {
		inspection, _, err := a.inspectBatchMembers(ctx, arguments, authorization)
		if err != nil {
			return newToolErrorResult(err.Error()), nil
		}
		return a.issueConfirmation(ctx, gate, arguments, authorization, inspection), nil
	}
	return a.confirmBatchMembers(ctx, gate, arguments, token, authorization)
}

func (a *apiAdapter) inspectBatchMembers(
	ctx context.Context,
	arguments map[string]any,
	authorization string,
) (*targetInspection, []batchMemberChange, error) {
	spaceArg := arguments["space"]
	updatesRaw, _ := arguments["updates"].([]any)
	changes := make([]batchMemberChange, 0, len(updatesRaw))
	summaryChanges := make([]any, 0, len(updatesRaw))
	stateParts := make([]any, 0, len(updatesRaw))

	for index, rawUpdate := range updatesRaw {
		update := apiObject(rawUpdate)
		member, _ := update["member"].(string)
		role, _ := update["role"].(string)
		inspection, err := a.inspectUpdateSpaceMember(ctx, map[string]any{
			"space":  spaceArg,
			"member": member,
			"body":   map[string]any{"role": role},
		}, authorization)
		if err != nil {
			return nil, nil, err
		}
		summary := apiObject(inspection.Summary["member"])
		blockers, _ := inspection.Summary["blockers"].([]string)
		item := map[string]any{
			"index":         index,
			"member":        summary["name"],
			"user":          summary["user"],
			"currentRole":   inspection.Summary["currentRole"],
			"requestedRole": role,
			"blockers":      blockers,
		}
		summaryChanges = append(summaryChanges, item)
		stateParts = append(stateParts, inspection.State)
		changes = append(changes, batchMemberChange{Member: member, Role: role})
	}

	summary := map[string]any{
		"action":  "batch_update_space_members",
		"space":   spaceArg,
		"total":   len(changes),
		"changes": summaryChanges,
		"effects": []string{
			fmtBatchEffect(len(changes), spaceArg),
			"All role changes are executed only after the returned token is confirmed with the identical batch arguments.",
		},
	}
	return &targetInspection{
		Summary:     summary,
		State:       stateParts,
		Fingerprint: deterministicFingerprint(stateParts),
	}, changes, nil
}

func fmtBatchEffect(count int, space any) string {
	return fmt.Sprintf("Change role for %d member(s) in Space %v as one confirmed batch.", count, space)
}

func (a *apiAdapter) confirmBatchMembers(
	ctx context.Context,
	gate confirmationGate,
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
		return newToolErrorResult("confirmation token does not match this batch operation; request a new preview"), nil
	}
	if record.ArgumentsCanonical != canonicalConfirmationArguments(arguments) {
		return newToolErrorResult("confirmation token is bound to different batch arguments; repeat the previewed batch exactly"), nil
	}
	_, actorKey, _ := a.inspectActor(ctx, authorization)
	if record.ActorKey != actorKey {
		return newToolErrorResult("confirmation token belongs to a different authenticated caller"), nil
	}

	switch record.Status {
	case confirmationStatusExecuted:
		return replayConfirmationRecord(record), nil
	case confirmationStatusFailed, confirmationStatusRejected:
		return newToolErrorResult(confirmationFailureMessage(record)), nil
	case confirmationStatusExpired:
		return newToolErrorResult("confirmation token has expired; request a new preview"), nil
	case confirmationStatusExecuting:
		return a.waitForConfirmation(ctx, tokenHash), nil
	}

	now := a.confirmations.now()
	if !record.ExpiresAt.After(now) {
		_ = a.confirmations.ledger.SetStatus(ctx, tokenHash, confirmationStatusExpired, "confirmation expired before execution", "")
		return newToolErrorResult("confirmation token has expired; request a new preview"), nil
	}

	inspection, changes, err := a.inspectBatchMembers(ctx, arguments, authorization)
	if err != nil {
		_ = a.confirmations.ledger.SetStatus(ctx, tokenHash, confirmationStatusRejected, err.Error(), "")
		return newToolErrorResult(err.Error()), nil
	}
	if inspection.Fingerprint != record.Fingerprint {
		message := "confirmation rejected because the batch targets, memberships, or caller permissions changed; request a new preview"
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

	spaceArg := arguments["space"]
	results := make([]any, 0, len(changes))
	succeeded, failed := 0, 0
	for _, change := range changes {
		operation := &openAPIOperation{
			OperationID: "SpaceService_UpdateSpaceMember",
			Method:      http.MethodPatch,
			Path:        "/api/spaces/{space}/members/{member}",
			RequestBody: &openAPIRequestBody{Required: true},
			Parameters: []openAPIParameter{
				{Name: "space", In: "path", Required: true, Schema: jsonSchema{"type": "string"}},
				{Name: "member", In: "path", Required: true, Schema: jsonSchema{"type": "string"}},
			},
		}
		itemArguments := map[string]any{
			"space":  spaceArg,
			"member": change.Member,
			"body":   map[string]any{"role": change.Role},
		}
		result, execErr := a.executeForward(ctx, operation, itemArguments, authorization)
		if execErr != nil {
			failed++
			results = append(results, map[string]any{"member": change.Member, "role": change.Role, "status": "failed", "error": execErr.Error()})
			continue
		}
		if result.IsError {
			failed++
			results = append(results, map[string]any{"member": change.Member, "role": change.Role, "status": "failed", "error": confirmationResultText(result)})
			continue
		}
		succeeded++
		member, _ := result.StructuredContent.(map[string]any)
		results = append(results, map[string]any{"member": change.Member, "role": change.Role, "status": "succeeded", "membership": member})
	}

	report := map[string]any{
		"space":     spaceArg,
		"total":     len(changes),
		"succeeded": succeeded,
		"failed":    failed,
		"results":   results,
	}
	combined := withConfirmationMetadata(report, record, false)
	resultJSON, _ := json.Marshal(combined)
	status := confirmationStatusExecuted
	errorMessage := ""
	if failed > 0 {
		status = confirmationStatusFailed
		details := make([]string, 0, failed)
		for _, rawResult := range results {
			item, ok := rawResult.(map[string]any)
			if !ok || item["status"] != "failed" {
				continue
			}
			details = append(details, fmt.Sprintf("%v: %v", item["member"], item["error"]))
		}
		errorMessage = fmt.Sprintf("batch completed with %d failed item(s): %s", failed, strings.Join(details, "; "))
	}
	if err := a.confirmations.ledger.SetStatus(ctx, tokenHash, status, errorMessage, string(resultJSON)); err != nil {
		return newToolErrorResult(err.Error()), nil
	}
	if failed > 0 {
		return newToolErrorResult(errorMessage), nil
	}
	return newStructuredToolResult(combined)
}
