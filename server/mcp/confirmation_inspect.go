package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/pkg/errors"
)

func (a *apiAdapter) inspectConfirmationTarget(
	ctx context.Context,
	gate confirmationGate,
	arguments map[string]any,
	authorization string,
) (*targetInspection, error) {
	switch gate.Action {
	case "delete_memo":
		return a.inspectDeleteMemo(ctx, arguments, authorization)
	case "move_memo_to_space":
		return a.inspectMoveMemo(ctx, arguments, authorization)
	case "update_space_member":
		return a.inspectUpdateSpaceMember(ctx, arguments, authorization)
	case "delete_space":
		return a.inspectDeleteSpace(ctx, arguments, authorization)
	case "delete_attachment":
		return a.inspectDeleteAttachment(ctx, arguments, authorization)
	default:
		return nil, errors.Errorf("unsupported confirmation action %q", gate.Action)
	}
}

func (a *apiAdapter) inspectDeleteMemo(ctx context.Context, arguments map[string]any, authorization string) (*targetInspection, error) {
	memoArgs := map[string]any{"memo": arguments["memo"]}
	code, rawMemo, err := a.fetchOperationJSON(ctx, memoGetOperation(), memoArgs, authorization)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load memo preview")
	}
	if err := requireAPIOK(code, rawMemo); err != nil {
		return nil, errors.Wrap(err, "failed to load memo preview")
	}
	memo := apiObject(rawMemo)
	memoName, _ := memo["name"].(string)
	if memoName == "" {
		memoName = resourceNameFromArgument("memos", arguments["memo"])
	}

	attachmentCode, rawAttachments, err := a.fetchOperationJSON(ctx, memoAttachmentsOperation(), memoArgs, authorization)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load memo attachment preview")
	}
	if err := requireAPIOK(attachmentCode, rawAttachments); err != nil {
		return nil, errors.Wrap(err, "failed to load memo attachment preview")
	}
	attachments := apiObjectList(rawAttachments, "attachments")

	commentArgs := map[string]any{
		"filter":   fmt.Sprintf("parent == %q", memoName),
		"pageSize": 1000,
	}
	commentCode, rawComments, err := a.fetchOperationJSON(ctx, memoListOperation(), commentArgs, authorization)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load memo comment preview")
	}
	if err := requireAPIOK(commentCode, rawComments); err != nil {
		return nil, errors.Wrap(err, "failed to load memo comment preview")
	}
	comments := apiObjectList(rawComments, "memos")

	attachmentSummaries := summarizeAttachments(attachments)
	commentSummaries := summarizeMemos(comments)
	summary := map[string]any{
		"action":     "delete_memo",
		"resource":   memoName,
		"title":      memoTitle(memo),
		"creator":    memo["creator"],
		"space":      memo["space"],
		"visibility": memo["visibility"],
		"updatedAt":  memo["updateTime"],
		"counts": map[string]any{
			"directComments": len(comments),
			"attachments":    len(attachments),
		},
		"attachments": attachmentSummaries,
		"comments":    commentSummaries,
		"effects": []string{
			"Permanently delete the memo and its complete comment subtree.",
			fmt.Sprintf("Delete %d linked attachment record(s) and clean up their stored objects.", len(attachments)),
			fmt.Sprintf("Include %d directly listed comment(s); nested replies are traversed and deleted by the transaction.", len(comments)),
			"Remove incident memo relations and invalidate derived/search state.",
		},
	}
	state := map[string]any{
		"memo":        memo,
		"attachments": attachments,
		"comments":    comments,
	}
	return &targetInspection{
		Summary:     summary,
		State:       state,
		Fingerprint: deterministicFingerprint(state),
	}, nil
}

func (a *apiAdapter) inspectMoveMemo(ctx context.Context, arguments map[string]any, authorization string) (*targetInspection, error) {
	memoArgs := map[string]any{"memo": arguments["memo"]}
	code, rawMemo, err := a.fetchOperationJSON(ctx, memoGetOperation(), memoArgs, authorization)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load memo preview")
	}
	if err := requireAPIOK(code, rawMemo); err != nil {
		return nil, errors.Wrap(err, "failed to load memo preview")
	}
	memo := apiObject(rawMemo)
	memoName, _ := memo["name"].(string)
	if memoName == "" {
		memoName = resourceNameFromArgument("memos", arguments["memo"])
	}

	body := apiObject(arguments["body"])
	targetValue, _ := body["space"].(string)
	var targetSpace map[string]any
	if targetValue != "" {
		spaceCode, rawSpace, err := a.fetchOperationJSON(ctx, spaceGetOperation(), map[string]any{"space": targetValue}, authorization)
		if err != nil {
			return nil, errors.Wrap(err, "failed to load target space preview")
		}
		if err := requireAPIOK(spaceCode, rawSpace); err != nil {
			return nil, errors.Wrap(err, "failed to load target space preview")
		}
		targetSpace = apiObject(rawSpace)
	}

	currentSpace := memo["space"]
	targetName, _ := targetSpace["name"].(string)
	if targetName == "" && targetValue != "" {
		targetName = resourceNameFromArgument("spaces", targetValue)
	}
	placement := "unassigned"
	if targetName != "" {
		placement = targetName
	}
	effects := []string{fmt.Sprintf("Move memo %s from %v to %s.", memoName, currentSpace, placement)}
	if memo["visibility"] == "SPACE" {
		effects = append(effects, "The memo uses SPACE visibility; the confirmation request must also include an explicit visibility update if placement changes audience access.")
	}
	summary := map[string]any{
		"action":       "move_memo_to_space",
		"resource":     memoName,
		"title":        memoTitle(memo),
		"currentSpace": currentSpace,
		"targetSpace":  targetSpace,
		"targetName":   targetName,
		"updatedAt":    memo["updateTime"],
		"visibility":   memo["visibility"],
		"effects":      effects,
	}
	state := map[string]any{"memo": memo, "targetSpace": targetSpace}
	return &targetInspection{Summary: summary, State: state, Fingerprint: deterministicFingerprint(state)}, nil
}

func (a *apiAdapter) inspectUpdateSpaceMember(ctx context.Context, arguments map[string]any, authorization string) (*targetInspection, error) {
	spaceArg := arguments["space"]
	memberArg := arguments["member"]
	spaceArgs := map[string]any{"space": spaceArg}
	memberArgs := map[string]any{"space": spaceArg, "member": memberArg}

	spaceCode, rawSpace, err := a.fetchOperationJSON(ctx, spaceGetOperation(), spaceArgs, authorization)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load space preview")
	}
	if err := requireAPIOK(spaceCode, rawSpace); err != nil {
		return nil, errors.Wrap(err, "failed to load space preview")
	}
	space := apiObject(rawSpace)

	memberCode, rawMember, err := a.fetchOperationJSON(ctx, spaceMemberGetOperation(), memberArgs, authorization)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load member preview")
	}
	if err := requireAPIOK(memberCode, rawMember); err != nil {
		return nil, errors.Wrap(err, "failed to load member preview")
	}
	member := apiObject(rawMember)

	listCode, rawMembers, err := a.fetchOperationJSON(ctx, spaceMembersListOperation(), map[string]any{"space": spaceArg, "pageSize": 1000}, authorization)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load space members preview")
	}
	if err := requireAPIOK(listCode, rawMembers); err != nil {
		return nil, errors.Wrap(err, "failed to load space members preview")
	}
	members := apiObjectList(rawMembers, "spaceMembers")

	body := apiObject(arguments["body"])
	requestedRole, _ := body["role"].(string)
	currentRole, _ := member["role"].(string)
	blockers := []string{}
	if requestedRole == "USER" && currentRole == "ADMIN" && memberAdminCount(members) <= 1 {
		blockers = append(blockers, "A space must retain at least one active ADMIN; this role change would remove the last administrator.")
	}
	summary := map[string]any{
		"action":        "update_space_member",
		"space":         space,
		"member":        member,
		"currentRole":   currentRole,
		"requestedRole": requestedRole,
		"members":       summarizeMembers(members),
		"blockers":      blockers,
		"effects":       []string{fmt.Sprintf("Change %s role from %s to %s.", member["name"], currentRole, requestedRole)},
	}
	state := map[string]any{"space": space, "member": member, "members": members}
	return &targetInspection{Summary: summary, State: state, Fingerprint: deterministicFingerprint(state)}, nil
}

func (a *apiAdapter) inspectDeleteSpace(ctx context.Context, arguments map[string]any, authorization string) (*targetInspection, error) {
	spaceArg := arguments["space"]
	code, rawSpace, err := a.fetchOperationJSON(ctx, spaceGetOperation(), map[string]any{"space": spaceArg}, authorization)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load space preview")
	}
	if err := requireAPIOK(code, rawSpace); err != nil {
		return nil, errors.Wrap(err, "failed to load space preview")
	}
	space := apiObject(rawSpace)
	spaceName, _ := space["name"].(string)
	if spaceName == "" {
		spaceName = resourceNameFromArgument("spaces", spaceArg)
	}

	memberCode, rawMembers, err := a.fetchOperationJSON(ctx, spaceMembersListOperation(), map[string]any{"space": spaceArg, "pageSize": 1000}, authorization)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load space members preview")
	}
	if err := requireAPIOK(memberCode, rawMembers); err != nil {
		return nil, errors.Wrap(err, "failed to load space members preview")
	}
	members := apiObjectList(rawMembers, "spaceMembers")

	memoArgs := map[string]any{"filter": fmt.Sprintf("space == %q", spaceName), "pageSize": 1000}
	memoCode, rawMemos, err := a.fetchOperationJSON(ctx, memoListOperation(), memoArgs, authorization)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load space memos preview")
	}
	if err := requireAPIOK(memoCode, rawMemos); err != nil {
		return nil, errors.Wrap(err, "failed to load space memos preview")
	}
	memos := apiObjectList(rawMemos, "memos")

	summary := map[string]any{
		"action":   "delete_space",
		"resource": spaceName,
		"space":    space,
		"members":  summarizeMembers(members),
		"memos":    summarizeMemos(memos),
		"counts":   map[string]any{"members": len(members), "memos": len(memos)},
		"effects": []string{
			fmt.Sprintf("Permanently delete space %s.", spaceName),
			fmt.Sprintf("Delete every memo currently placed in the space: %d listed memo(s), including their comment subtrees and attachments.", len(memos)),
			fmt.Sprintf("Remove %d accepted membership(s) and related invitations.", len(members)),
		},
	}
	state := map[string]any{"space": space, "members": members, "memos": memos}
	return &targetInspection{Summary: summary, State: state, Fingerprint: deterministicFingerprint(state)}, nil
}

func (a *apiAdapter) inspectDeleteAttachment(ctx context.Context, arguments map[string]any, authorization string) (*targetInspection, error) {
	attachmentArg := arguments["attachment"]
	code, rawAttachment, err := a.fetchOperationJSON(ctx, attachmentGetOperation(), map[string]any{"attachment": attachmentArg}, authorization)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load attachment preview")
	}
	if err := requireAPIOK(code, rawAttachment); err != nil {
		return nil, errors.Wrap(err, "failed to load attachment preview")
	}
	attachment := apiObject(rawAttachment)
	summary := map[string]any{
		"action":     "delete_attachment",
		"resource":   attachment["name"],
		"attachment": attachment,
		"effects":    []string{fmt.Sprintf("Delete attachment %s (%s, %v bytes) and its stored object.", attachment["filename"], attachment["type"], attachment["size"])},
	}
	return &targetInspection{Summary: summary, State: map[string]any{"attachment": attachment}, Fingerprint: deterministicFingerprint(attachment)}, nil
}

func resourceNameFromArgument(collection string, value any) string {
	text, ok := value.(string)
	if !ok || text == "" {
		return collection + "/unknown"
	}
	prefix := collection + "/"
	if strings.HasPrefix(text, prefix) {
		return text
	}
	return prefix + text
}
