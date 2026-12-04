import { getRequestToken } from "@/connect";

export const ATTACHMENT_CLEANUP_TASKS_PATH = "/api/attachment-cleanup-tasks";

export type AttachmentCleanupStatus = "PENDING" | "RUNNING" | "FAILED" | "SUCCEEDED" | "BLOCKED";

export interface AttachmentCleanupTask {
  uid: string;
  name: string;
  attachmentName: string;
  attachmentUid: string;
  attachmentCreatorId: number;
  actorUserId: number;
  filename: string;
  mimeType: string;
  size: number;
  storageType: "LOCAL" | "S3" | string;
  status: AttachmentCleanupStatus;
  attempts: number;
  lastError?: string;
  createdAt: number;
  updatedAt: number;
  finishedAt?: number;
}

export interface AttachmentCleanupTaskList {
  tasks: AttachmentCleanupTask[];
  nextPageToken?: string;
}

export interface ListAttachmentCleanupTasksParams {
  pageSize?: number;
  pageToken?: string;
  status?: AttachmentCleanupStatus;
}

async function requestAttachmentCleanup<T>(path: string, init?: RequestInit): Promise<T> {
  const token = await getRequestToken();
  const headers = new Headers(init?.headers);
  headers.set("Accept", "application/json");
  if (token) {
    headers.set("Authorization", `Bearer ${token}`);
  }

  const response = await fetch(path, {
    ...init,
    headers,
    credentials: "include",
  });

  if (!response.ok) {
    let message = `Attachment cleanup request failed (${response.status})`;
    try {
      const body = (await response.json()) as { message?: unknown };
      if (typeof body.message === "string" && body.message.trim()) {
        message = body.message;
      }
    } catch {
      // Keep the HTTP status message when the error body is not JSON.
    }
    throw new Error(message);
  }

  return (await response.json()) as T;
}

export const attachmentCleanupApi = {
  async list(params: ListAttachmentCleanupTasksParams = {}): Promise<AttachmentCleanupTaskList> {
    const search = new URLSearchParams();
    if (params.pageSize !== undefined) {
      search.set("pageSize", String(params.pageSize));
    }
    if (params.pageToken) {
      search.set("pageToken", params.pageToken);
    }
    if (params.status) {
      search.set("status", params.status);
    }
    const query = search.toString();
    return requestAttachmentCleanup<AttachmentCleanupTaskList>(
      `${ATTACHMENT_CLEANUP_TASKS_PATH}${query ? `?${query}` : ""}`,
    );
  },

  async retry(taskUid: string): Promise<AttachmentCleanupTask> {
    return requestAttachmentCleanup<AttachmentCleanupTask>(
      `${ATTACHMENT_CLEANUP_TASKS_PATH}/${encodeURIComponent(taskUid)}/retry`,
      { method: "POST" },
    );
  },
};
