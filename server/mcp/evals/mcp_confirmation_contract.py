#!/usr/bin/env python3
"""Deterministic end-to-end contract for Memos MCP destructive confirmation.

This harness talks to a running Memos server over its Streamable HTTP MCP
endpoint using only the Python standard library. It is intentionally a real
tool-calling client: every MCP operation is a JSON-RPC ``tools/call`` request,
and the permission/target changes between preview and confirmation are made
through the public REST API as a second management client.

Examples:
  python3 mcp_confirmation_contract.py all \
    --base-url http://127.0.0.1:18081 \
    --evidence /tmp/mcp-confirmation-evidence.json \
    --expiry-token-out /tmp/mcp-confirmation-expiry.json

  python3 mcp_confirmation_contract.py replay-expired \
    --base-url http://127.0.0.1:18081 \
    --token-file /tmp/mcp-confirmation-expiry.json \
    --evidence /tmp/mcp-confirmation-expired-evidence.json
"""

from __future__ import annotations

import argparse
import base64
import json
import os
import time
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any


class ContractError(RuntimeError):
    pass


class MCPCallError(ContractError):
    def __init__(self, message: str, result: dict[str, Any] | None = None):
        super().__init__(message)
        self.result = result or {}


def http_json(method: str, url: str, token: str | None = None, body: Any = None) -> tuple[int, Any]:
    headers = {"Accept": "application/json, text/event-stream"}
    data = None
    if body is not None:
        data = json.dumps(body, ensure_ascii=False).encode("utf-8")
        headers["Content-Type"] = "application/json"
    if token:
        headers["Authorization"] = f"Bearer {token}"
    request = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            payload = response.read()
            status = response.status
    except urllib.error.HTTPError as exc:
        payload = exc.read()
        status = exc.code
    except OSError as exc:
        raise ContractError(f"request to {url} failed: {exc}") from exc
    try:
        return status, json.loads(payload.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError):
        return status, {"raw": payload.decode("utf-8", errors="replace")}


class MCPClient:
    def __init__(self, base_url: str, token: str, label: str):
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.label = label
        self.request_id = 0

    def call(self, tool: str, arguments: dict[str, Any], *, allow_error: bool = False) -> dict[str, Any]:
        self.request_id += 1
        payload = {
            "jsonrpc": "2.0",
            "id": self.request_id,
            "method": "tools/call",
            "params": {"name": tool, "arguments": arguments},
        }
        status, response = http_json("POST", f"{self.base_url}/mcp", self.token, payload)
        if status != 200:
            raise ContractError(f"{self.label}: MCP HTTP {status}: {response}")
        if "error" in response:
            raise ContractError(f"{self.label}: JSON-RPC error for {tool}: {response['error']}")
        result = response.get("result") or {}
        if result.get("isError"):
            text = ""
            for block in result.get("content") or []:
                if isinstance(block, dict) and block.get("type") == "text":
                    text += str(block.get("text", ""))
            if allow_error:
                return {"__toolError__": text, "__result__": result}
            raise MCPCallError(f"{self.label}: {tool} failed: {text}", result)
        structured = result.get("structuredContent")
        if isinstance(structured, dict):
            return structured
        for block in result.get("content") or []:
            if isinstance(block, dict) and block.get("type") == "text":
                try:
                    parsed = json.loads(str(block.get("text", "")))
                    if isinstance(parsed, dict):
                        return parsed
                except json.JSONDecodeError:
                    pass
        raise ContractError(f"{self.label}: {tool} returned no structured object: {result}")


class Evidence:
    def __init__(self, path: str | None, run_id: str):
        self.path = Path(path) if path else None
        self.data: dict[str, Any] = {"runId": run_id, "startedAt": time.time(), "steps": [], "checks": []}

    def step(self, name: str, payload: Any) -> None:
        record = {"name": name, "at": time.time(), "payload": payload}
        self.data["steps"].append(record)
        print(f"R9_E2E_STEP {name} {json.dumps(payload, ensure_ascii=False, sort_keys=True)[:2000]}")
        self.flush()

    def check(self, name: str, condition: bool, detail: Any = None) -> None:
        record = {"name": name, "ok": bool(condition), "detail": detail}
        self.data["checks"].append(record)
        print(f"R9_E2E_CHECK {name} ok={bool(condition)} {json.dumps(detail, ensure_ascii=False, sort_keys=True)[:1200]}")
        if not condition:
            self.flush()
            raise ContractError(f"check failed: {name}: {detail}")

    def flush(self) -> None:
        if self.path:
            self.path.parent.mkdir(parents=True, exist_ok=True)
            self.path.write_text(json.dumps(self.data, ensure_ascii=False, indent=2, sort_keys=True) + "\n", encoding="utf-8")

    def finish(self) -> None:
        self.data["finishedAt"] = time.time()
        self.data["allChecksPassed"] = all(item["ok"] for item in self.data["checks"])
        self.flush()


def sign_in(base_url: str, username: str, password: str) -> str:
    status, response = http_json(
        "POST",
        f"{base_url.rstrip('/')}/api/auth/signin",
        None,
        {"passwordCredentials": {"username": username, "password": password}},
    )
    if status != 200 or not response.get("accessToken"):
        raise ContractError(f"sign-in failed for {username}: HTTP {status} {response}")
    return str(response["accessToken"])


def rest(base_url: str, token: str, method: str, path: str, body: Any = None) -> tuple[int, Any]:
    return http_json(method, f"{base_url.rstrip('/')}{path}", token, body)


def rid() -> str:
    raw = os.environ.get("RUN_ID", str(int(time.time() * 1000)))
    return "".join(ch for ch in raw if ch.isalnum())[-10:].lower()


def base_passwords() -> dict[str, str]:
    return {
        "admin": os.environ.get("MEMOS_E2E_ADMIN_PASSWORD", "E2e-admin-pass-123!"),
        "boss": os.environ.get("MEMOS_E2E_BOSS_PASSWORD", "E2e-boss-pass-123!"),
        "member": os.environ.get("MEMOS_E2E_MEMBER_PASSWORD", "E2e-member-pass-123!"),
    }


def require_preview(preview: dict[str, Any], action: str) -> str:
    if preview.get("confirmationRequired") is not True or preview.get("status") != "preview":
        raise ContractError(f"expected confirmation preview, got {preview}")
    if preview.get("action") != action:
        raise ContractError(f"expected action {action}, got {preview.get('action')}")
    token = preview.get("confirmationToken")
    if not isinstance(token, str) or not token.startswith("mcpconf_"):
        raise ContractError(f"missing confirmation token: {preview}")
    return token


def call_with_token(client: MCPClient, tool: str, arguments: dict[str, Any], token: str) -> dict[str, Any]:
    return client.call(tool, {**arguments, "confirmationToken": token})


def run_all(args: argparse.Namespace) -> int:
    run = rid()
    evidence = Evidence(args.evidence, run)
    passwords = base_passwords()
    base = args.base_url.rstrip("/")

    admin_token = sign_in(base, "admin", passwords["admin"])
    boss_token = sign_in(base, "boss", passwords["boss"])
    member_token = sign_in(base, "member", passwords["member"])
    client_a = MCPClient(base, admin_token, "client-a")
    client_b = MCPClient(base, admin_token, "client-b")
    boss_client = MCPClient(base, boss_token, "boss-client")
    member_client = MCPClient(base, member_token, "member-client")
    evidence.step("signed-in-three-clients", {"runId": run})

    # --- Scenario 1: duplicate memo with an attachment: preview, confirm, replay, second client.
    cleanup_space_id = f"clean{run}"
    cleanup_space = client_a.call("space_create_space", {
        "spaceId": cleanup_space_id,
        "body": {"title": "MCP Confirmation Cleanup", "description": "Deterministic E2E"},
    })
    cleanup_space_name = cleanup_space["name"]
    evidence.step("created-cleanup-space", cleanup_space)

    duplicate_uid = f"dup{run}"
    duplicate_memo = client_a.call("memo_create_memo", {
        "memoId": duplicate_uid,
        "body": {"content": f"# Duplicate cleanup {run}\n\nIdentical duplicate body with an attached file.", "visibility": "PRIVATE"},
    })
    duplicate_name = duplicate_memo["name"]
    attachment_id = f"att{run}"
    attachment = client_a.call("attachment_create_attachment", {
        "attachmentId": attachment_id,
        "body": {
            "filename": "duplicate-evidence.txt",
            "type": "text/plain",
            "content": base64.b64encode(b"associated attachment bytes\n").decode("ascii"),
            "memo": duplicate_name,
        },
    })
    attachment_name = attachment["name"]
    evidence.step("created-duplicate-memo-and-attachment", {"memo": duplicate_name, "attachment": attachment_name})

    delete_args = {"memo": duplicate_name}
    delete_preview = client_a.call("memo_delete_memo", delete_args)
    delete_token = require_preview(delete_preview, "delete_memo")
    evidence.check("delete-preview-lists-attachment", delete_preview["preview"]["counts"]["attachments"] >= 1, delete_preview["preview"]["counts"])

    status, memo_before = rest(base, admin_token, "GET", f"/api/memos/{duplicate_uid}")
    evidence.check("preview-did-not-delete-memo", status == 200 and memo_before.get("name") == duplicate_name, {"status": status})
    attachments_before = client_a.call("memo_list_memo_attachments", {"memo": duplicate_name})
    evidence.check("preview-did-not-delete-attachment", len(attachments_before.get("attachments", [])) == 1, attachments_before)

    delete_confirmed = call_with_token(client_a, "memo_delete_memo", delete_args, delete_token)
    evidence.check("first-confirmation-executed-delete", delete_confirmed.get("confirmation", {}).get("status") == "executed", delete_confirmed.get("confirmation"))

    duplicate_replay = call_with_token(client_b, "memo_delete_memo", delete_args, delete_token)
    evidence.check("second-client-duplicate-confirmation-is-idempotent", duplicate_replay.get("confirmation", {}).get("idempotentReplay") is True, duplicate_replay.get("confirmation"))

    memo_status, memo_after = rest(base, admin_token, "GET", f"/api/memos/{duplicate_uid}")
    attachment_status, attachment_after = rest(base, admin_token, "GET", f"/api/attachments/{attachment_id}")
    second_client_memo = client_b.call("memo_get_memo", {"memo": duplicate_name}, allow_error=True)
    second_client_attachment = client_b.call("attachment_get_attachment", {"attachment": attachment_name}, allow_error=True)
    terminal = {
        "restMemoStatus": memo_status,
        "restAttachmentStatus": attachment_status,
        "mcpMemoError": second_client_memo.get("__toolError__"),
        "mcpAttachmentError": second_client_attachment.get("__toolError__"),
    }
    evidence.check("second-client-sees-deleted-memo", memo_status == 404 and "not found" in str(second_client_memo.get("__toolError__", "")).lower(), terminal)
    evidence.check("second-client-sees-deleted-attachment", attachment_status == 404 and "not found" in str(second_client_attachment.get("__toolError__", "")).lower(), terminal)
    evidence.step("delete-terminal-state", terminal)

    # --- Scenario 2: target edited after preview => old token rejected.
    changed_uid = f"chg{run}"
    changed_memo = client_a.call("memo_create_memo", {
        "memoId": changed_uid,
        "body": {"content": f"Before preview edit {run}", "visibility": "PRIVATE"},
    })
    changed_name = changed_memo["name"]
    changed_preview = client_a.call("memo_delete_memo", {"memo": changed_name})
    changed_token = require_preview(changed_preview, "delete_memo")
    edit_status, edit_response = rest(base, admin_token, "PATCH", f"/api/memos/{changed_uid}?updateMask=content", {"content": f"Edited after preview {run}"})
    evidence.check("second-management-client-edited-target", edit_status == 200 and "Edited after preview" in edit_response.get("content", ""), {"status": edit_status})
    rejected = client_a.call("memo_delete_memo", {"memo": changed_name, "confirmationToken": changed_token}, allow_error=True)
    evidence.check("stale-token-rejected-after-target-change", "previewed target" in rejected.get("__toolError__", ""), rejected.get("__toolError__"))
    changed_status, changed_after = rest(base, admin_token, "GET", f"/api/memos/{changed_uid}")
    evidence.check("rejected-confirmation-did-not-delete", changed_status == 200 and "Edited after preview" in changed_after.get("content", ""), {"status": changed_status})

    # A fresh preview/confirm can still clean up the changed target.
    cleanup_preview = client_a.call("memo_delete_memo", {"memo": changed_name})
    cleanup_token = require_preview(cleanup_preview, "delete_memo")
    client_a.call("memo_delete_memo", {"memo": changed_name, "confirmationToken": cleanup_token})
    cleanup_status, _ = rest(base, admin_token, "GET", f"/api/memos/{changed_uid}")
    evidence.check("new-confirmation-after-rejection-succeeds", cleanup_status == 404, {"status": cleanup_status})

    # --- Scenario 3: move a memo into a Space with preview token.
    move_uid = f"move{run}"
    move_memo = client_a.call("memo_create_memo", {
        "memoId": move_uid,
        "body": {"content": f"Move me into cleanup space {run}", "visibility": "PUBLIC"},
    })
    move_name = move_memo["name"]
    move_args = {"memo": move_name, "updateMask": "space", "body": {"space": cleanup_space_name}}
    move_preview = client_a.call("memo_update_memo", move_args)
    move_token = require_preview(move_preview, "move_memo_to_space")
    evidence.check("move-preview-shows-destination", move_preview["preview"].get("targetName") == cleanup_space_name, move_preview["preview"])
    move_confirmed = call_with_token(client_a, "memo_update_memo", move_args, move_token)
    evidence.check("move-confirmation-updates-placement", move_confirmed.get("space") == cleanup_space_name, {"space": move_confirmed.get("space")})
    moved_by_b = client_b.call("memo_get_memo", {"memo": move_name})
    evidence.check("second-client-sees-moved-space", moved_by_b.get("space") == cleanup_space_name, {"space": moved_by_b.get("space")})

    # --- Scenario 4: permission revocation rejects old member-role token; batch then converges.
    gov_id = f"gov{run}"
    gov_space = client_a.call("space_create_space", {"spaceId": gov_id, "body": {"title": "Governance Batch", "description": "Permission and batch E2E"}})
    gov_name = gov_space["name"]
    boss_invitation = client_a.call("space_create_space_invitation", {
        "space": gov_name,
        "body": {"invitee": "users/boss", "role": "ADMIN"},
    })
    member_invitation = client_a.call("space_create_space_invitation", {
        "space": gov_name,
        "body": {"invitee": "users/member", "role": "USER"},
    })
    evidence.step("created-governance-invitations", {"boss": boss_invitation.get("name"), "member": member_invitation.get("name")})
    boss_client.call("space_accept_space_invitation", {"space": gov_name, "invitation": f"{gov_name}/invitations/boss"})
    member_client.call("space_accept_space_invitation", {"space": gov_name, "invitation": f"{gov_name}/invitations/member"})

    member_change_args = {
        "space": gov_name,
        "member": f"{gov_name}/members/member",
        "body": {"role": "ADMIN"},
    }
    permission_preview = client_a.call("space_update_space_member", member_change_args)
    permission_token = require_preview(permission_preview, "update_space_member")

    # The second administrator revokes the previewing admin's Space role through REST.
    demote_status, demote_response = rest(
        base, boss_token, "PATCH", f"/api/spaces/{gov_id}/members/admin?updateMask=role", {"role": "USER"}
    )
    evidence.check("second-admin-revoked-previewers-space-admin", demote_status == 200 and demote_response.get("role") == "USER", {"status": demote_status, "response": demote_response})
    stale_permission = client_a.call("space_update_space_member", {**member_change_args, "confirmationToken": permission_token}, allow_error=True)
    evidence.check("permission-revocation-rejects-old-confirmation", "permissions changed" in stale_permission.get("__toolError__", ""), stale_permission.get("__toolError__"))
    members_after_rejection = boss_client.call("space_list_space_members", {"space": gov_name, "pageSize": 100})
    roles = {item.get("user"): item.get("role") for item in members_after_rejection.get("spaceMembers", [])}
    evidence.check("rejected-member-role-change-did-not-apply", roles.get("users/member") == "USER", roles)

    batch_args = {
        "space": gov_name,
        "updates": [
            {"member": "member", "role": "ADMIN"},
            {"member": "admin", "role": "ADMIN"},
        ],
    }
    batch_preview = boss_client.call("space_batch_update_members", batch_args)
    batch_token = require_preview(batch_preview, "batch_update_space_members")
    evidence.check("batch-preview-has-two-items", batch_preview["preview"]["total"] == 2, batch_preview["preview"])
    batch_confirmed = call_with_token(boss_client, "space_batch_update_members", batch_args, batch_token)
    evidence.check("batch-confirmation-succeeds-for-all", batch_confirmed.get("succeeded") == 2 and batch_confirmed.get("failed") == 0, {k: batch_confirmed.get(k) for k in ("total", "succeeded", "failed", "results")})

    final_members = client_b.call("space_list_space_members", {"space": gov_name, "pageSize": 100})
    final_roles = {item.get("user"): item.get("role") for item in final_members.get("spaceMembers", [])}
    evidence.check("second-client-sees-batch-final-roles", final_roles.get("users/member") == "ADMIN" and final_roles.get("users/admin") == "ADMIN" and final_roles.get("users/boss") == "ADMIN", final_roles)
    batch_replay = call_with_token(boss_client, "space_batch_update_members", batch_args, batch_token)
    evidence.check("batch-token-replay-is-idempotent", batch_replay.get("confirmation", {}).get("idempotentReplay") is True, batch_replay.get("confirmation"))

    # Leave a freshly previewed token whose TTL is intentionally short for the
    # orchestrator's stop/restart expiry replay.
    expiry_uid = f"exp{run}"
    expiry_memo = client_a.call("memo_create_memo", {"memoId": expiry_uid, "body": {"content": f"Expiry restart target {run}", "visibility": "PRIVATE"}})
    expiry_preview = client_a.call("memo_delete_memo", {"memo": expiry_memo["name"]})
    expiry_token = require_preview(expiry_preview, "delete_memo")
    expiry_file = Path(args.expiry_token_out) if args.expiry_token_out else None
    expiry_payload = {"token": expiry_token, "memo": expiry_memo["name"], "uid": expiry_uid, "runId": run}
    if expiry_file:
        expiry_file.parent.mkdir(parents=True, exist_ok=True)
        expiry_file.write_text(json.dumps(expiry_payload, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    evidence.step("created-expiry-restart-token", {"tokenPrefix": expiry_token[:20], "memo": expiry_memo["name"], "tokenFile": str(expiry_file) if expiry_file else None})

    evidence.finish()
    print(f"R9_E2E_PASS evidence={args.evidence} run={run}")
    return 0


def run_replay_expired(args: argparse.Namespace) -> int:
    token_file = Path(args.token_file)
    payload = json.loads(token_file.read_text(encoding="utf-8"))
    passwords = base_passwords()
    base = args.base_url.rstrip("/")
    admin_token = sign_in(base, "admin", passwords["admin"])
    client = MCPClient(base, admin_token, "restart-client")
    evidence = Evidence(args.evidence, payload.get("runId", "expired-replay"))
    result = client.call("memo_delete_memo", {"memo": payload["memo"], "confirmationToken": payload["token"]}, allow_error=True)
    error_text = result.get("__toolError__", "")
    evidence.check("expired-token-rejected-after-restart", "expired" in error_text.lower(), error_text)
    status, memo = rest(base, admin_token, "GET", f"/api/memos/{payload['uid']}")
    evidence.check("expired-replay-did-not-delete-memo", status == 200 and memo.get("name") == payload["memo"], {"status": status})
    evidence.finish()
    print("R9_E2E_EXPIRY_PASS")
    return 0


def main() -> int:
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="command", required=True)
    all_parser = sub.add_parser("all")
    all_parser.add_argument("--base-url", default="http://127.0.0.1:18081")
    all_parser.add_argument("--evidence", default="artifacts/mcp-confirmation-e2e.json")
    all_parser.add_argument("--expiry-token-out", default="/tmp/mcp-confirmation-expiry.json")

    expiry_parser = sub.add_parser("replay-expired")
    expiry_parser.add_argument("--base-url", default="http://127.0.0.1:18081")
    expiry_parser.add_argument("--token-file", required=True)
    expiry_parser.add_argument("--evidence", default="artifacts/mcp-confirmation-expired-evidence.json")

    args = parser.parse_args()
    try:
        if args.command == "all":
            return run_all(args)
        return run_replay_expired(args)
    except ContractError as exc:
        print(f"R9_E2E_FAIL {exc}", flush=True)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
