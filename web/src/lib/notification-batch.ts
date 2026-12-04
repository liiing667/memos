import { getAccessToken } from "@/auth-state";
import { getRequestToken, refreshAccessToken } from "@/connect";
import { reachabilityFetch } from "@/lib/offline/reachability";

export type BatchNotificationTarget = "ARCHIVED";

const HTTP_UNAUTHORIZED = 401;

export type BatchNotificationOutcome = "succeeded" | "failed" | "skipped";

export interface BatchNotificationItemResult {
  name: string;
  ok: boolean;
  outcome?: BatchNotificationOutcome;
  retryable?: boolean;
  status?: string;
  code?: string;
  message?: string;
}

export interface BatchUpdateNotificationsResponse {
  results: BatchNotificationItemResult[];
  succeededCount: number;
  failedCount: number;
  skippedCount?: number;
  requestedCount: number;
}

interface GatewayErrorBody {
  message?: string;
  error?: { message?: string };
}

function extractErrorMessage(payload: unknown): string | undefined {
  if (!payload || typeof payload !== "object") return undefined;
  const body = payload as GatewayErrorBody;
  return body.message || body.error?.message;
}

function normalizeResponse(payload: unknown, names: readonly string[]): BatchUpdateNotificationsResponse {
  const raw = payload && typeof payload === "object" ? (payload as Partial<BatchUpdateNotificationsResponse>) : {};
  const results: BatchNotificationItemResult[] = Array.isArray(raw.results)
    ? raw.results.map((result, index) => ({
        name: typeof result?.name === "string" ? result.name : (names[index] ?? ""),
        ok: result?.ok === true,
        outcome: (result?.outcome as BatchNotificationOutcome | undefined) ?? (result?.ok ? "succeeded" : "failed"),
        retryable: typeof result?.retryable === "boolean" ? result.retryable : result?.ok !== true,
        status: typeof result?.status === "string" ? result.status : undefined,
        code: typeof result?.code === "string" ? result.code : undefined,
        message: typeof result?.message === "string" ? result.message : undefined,
      }))
    : names.map((name) => ({
        name,
        ok: false,
        outcome: "failed" as BatchNotificationOutcome,
        retryable: true,
        message: "Batch response omitted this item",
      }));

  const succeededCount = typeof raw.succeededCount === "number" ? raw.succeededCount : results.filter((result) => result.ok).length;
  const failedCount = typeof raw.failedCount === "number" ? raw.failedCount : results.length - succeededCount;
  const skippedCount =
    typeof raw.skippedCount === "number" ? raw.skippedCount : results.filter((result) => result.outcome === "skipped").length;
  return {
    results,
    succeededCount,
    failedCount,
    skippedCount,
    requestedCount: typeof raw.requestedCount === "number" ? raw.requestedCount : names.length,
  };
}

/**
 * Sends one frozen snapshot of notification resource names to the batch endpoint.
 * The caller must capture the names at click time; this function never reads the
 * current query list, so notifications arriving after the snapshot cannot join it.
 */
export async function batchArchiveNotifications(parentName: string, names: readonly string[]): Promise<BatchUpdateNotificationsResponse> {
  const snapshot = [...new Set(names.filter((name) => name.trim().length > 0))];
  if (snapshot.length === 0) {
    throw new Error("No notifications were selected");
  }

  const endpoint = `${window.location.origin}/api/${parentName}/notifications:batchUpdate`;
  const send = async (token: string | null) =>
    reachabilityFetch(endpoint, {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
      },
      body: JSON.stringify({ names: snapshot, status: "ARCHIVED" }),
    });

  let token = await getRequestToken();
  let response = await send(token);
  if (response.status === HTTP_UNAUTHORIZED) {
    try {
      await refreshAccessToken();
      token = getAccessToken();
      response = await send(token);
    } catch {
      // The original 401 response is handled below and the app's auth guard redirects.
    }
  }

  const text = await response.text();
  let payload: unknown = null;
  if (text.trim().length > 0) {
    try {
      payload = JSON.parse(text);
    } catch {
      payload = null;
    }
  }

  if (!response.ok) {
    throw new Error(extractErrorMessage(payload) ?? `Notification batch update failed (HTTP ${response.status})`);
  }

  return normalizeResponse(payload, snapshot);
}
