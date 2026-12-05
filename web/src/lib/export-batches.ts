export type ExportBatchStatus = "running" | "succeeded" | "interrupted" | "failed";

export interface ExportBatchCounts {
  memos: number;
  attachments: number;
}

export interface ExportBatchGeneration {
  id: string;
  runId: string;
  queueId: string;
  username: string;
  sequence: number;
  status: ExportBatchStatus;
  attempt: number;
  startedAt: string;
  updatedAt: string;
  completedAt?: string;
  items: string[];
  plannedCounts: ExportBatchCounts;
  manifestCounts?: ExportBatchCounts;
  actualCounts: ExportBatchCounts;
  archiveFile?: string;
  quarantineFile?: string;
  sha256?: string;
  size?: number;
  warnings?: string[];
  error?: string;
  recovered?: boolean;
}

export interface ExportBatchRun {
  id: string;
  queueId: string;
  username: string;
  status: ExportBatchStatus;
  startedAt: string;
  updatedAt: string;
  completedAt?: string;
  chunkSize: number;
  totalItems: number;
  remainingItems: number;
  completedItems: number;
  generationIds: string[];
  error?: string;
}

export interface ExportBatchHistory {
  generations: ExportBatchGeneration[];
  runs: ExportBatchRun[];
}

export interface ExportBatchAttachmentFile {
  uid: string;
  filename: string;
  path?: string;
  sha256?: string;
  size: number;
}

export interface ExportBatchFileEntry {
  memoUid: string;
  recordPath: string;
  contentPath: string;
  attachments: ExportBatchAttachmentFile[];
}

export interface ExportBatchInspection {
  generationId: string;
  archiveFile: string;
  scopeUsername?: string;
  manifestCounts: ExportBatchCounts;
  actualCounts: ExportBatchCounts;
  warnings: string[];
  files: ExportBatchFileEntry[];
}

export interface ExportBatchRunResult {
  run: ExportBatchRun;
  generations: ExportBatchGeneration[];
  remaining: { key: string; label?: string }[];
}

export interface RunExportBatchResponse {
  result: ExportBatchRunResult;
  error?: string;
}

const exportBatchesUrl = "/file/admin/export-batches";

async function parseJsonResponse<T>(response: Response): Promise<T> {
  if (!response.ok) {
    let message = `Export batch request failed with status ${response.status}`;
    try {
      const body = (await response.json()) as { message?: string };
      if (body.message) message = body.message;
    } catch {
      // The error envelope is JSON for these handlers, but keep the status fallback.
    }
    throw new Error(message);
  }
  return (await response.json()) as T;
}

export async function listExportBatches(): Promise<ExportBatchHistory> {
  const response = await fetch(exportBatchesUrl, { method: "GET", credentials: "same-origin" });
  return parseJsonResponse<ExportBatchHistory>(response);
}

export async function runExportBatch(username?: string, chunkSize?: number): Promise<RunExportBatchResponse> {
  const response = await fetch(exportBatchesUrl, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ username: username ?? "", chunkSize: chunkSize ?? 0 }),
  });
  return parseJsonResponse<RunExportBatchResponse>(response);
}

export async function inspectExportBatchGeneration(generationId: string): Promise<ExportBatchInspection> {
  const response = await fetch(`${exportBatchesUrl}/generations/${encodeURIComponent(generationId)}`, {
    method: "GET",
    credentials: "same-origin",
  });
  return parseJsonResponse<ExportBatchInspection>(response);
}

export function exportBatchGenerationDownloadUrl(generationId: string): string {
  return `${exportBatchesUrl}/generations/${encodeURIComponent(generationId)}/download`;
}
