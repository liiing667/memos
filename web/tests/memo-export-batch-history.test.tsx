import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, within } from "@testing-library/react";
import type { PropsWithChildren } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import MemoExportBatchHistory from "@/components/Settings/MemoExportBatchHistory";
import type { ExportBatchGeneration } from "@/lib/export-batches";

const mocks = vi.hoisted(() => ({
  listHistory: vi.fn(),
  runBatch: vi.fn(),
  inspectGeneration: vi.fn(),
  download: vi.fn(),
  toastAdd: vi.fn(),
}));

vi.mock("@/lib/export-batches", () => ({
  listExportBatches: mocks.listHistory,
  runExportBatch: mocks.runBatch,
  inspectExportBatchGeneration: mocks.inspectGeneration,
  exportBatchGenerationDownloadUrl: (generationId: string) => `/file/admin/export-batches/generations/${generationId}/download`,
}));

vi.mock("@/lib/browser", () => ({
  downloadFileFromUrl: mocks.download,
}));

vi.mock("@/lib/toast", () => ({
  toast: { add: mocks.toastAdd },
  showErrorToast: vi.fn(),
}));

const translate = (key: string, params?: Record<string, unknown>) => {
  const labels: Record<string, string> = {
    "setting.memo-export.batch-title": "Nightly batch generations",
    "setting.memo-export.batch-run-action": "Run batch now",
    "setting.memo-export.batch-status-interrupted": "Interrupted",
    "setting.memo-export.batch-status-succeeded": "Complete",
    "setting.memo-export.batch-files": "File list",
    "setting.memo-export.batch-hide-files": "Hide file list",
    "setting.memo-export.batch-download": "Download",
    "setting.memo-export.batch-actual-memos": "{{count}} records reopened",
    "setting.memo-export.batch-run-success": "Batch complete: {{count}} memos.",
  };
  let value = labels[key] ?? key;
  for (const [name, replacement] of Object.entries(params ?? {})) {
    value = value.replace(`{{${name}}}`, String(replacement));
  }
  return value;
};

vi.mock("@/utils/i18n", () => ({
  useTranslate: () => translate,
}));

const interruptedGeneration: ExportBatchGeneration = {
  id: "gen-interrupted",
  runId: "run-interrupted",
  queueId: "user:admin",
  username: "admin",
  sequence: 2,
  status: "interrupted",
  attempt: 1,
  startedAt: "2026-12-06T05:00:00Z",
  updatedAt: "2026-12-06T05:00:01Z",
  items: ["memo-004", "memo-005"],
  plannedCounts: { memos: 2, attachments: 0 },
  actualCounts: { memos: 0, attachments: 0 },
  quarantineFile: "quarantine/gen-interrupted.partial.zip",
  error: "simulated ENOSPC",
};

const completeGeneration: ExportBatchGeneration = {
  id: "gen-complete",
  runId: "run-complete",
  queueId: "user:admin",
  username: "admin",
  sequence: 1,
  status: "succeeded",
  attempt: 1,
  startedAt: "2026-12-06T04:59:00Z",
  updatedAt: "2026-12-06T04:59:02Z",
  completedAt: "2026-12-06T04:59:02Z",
  items: ["memo-001"],
  plannedCounts: { memos: 1, attachments: 1 },
  manifestCounts: { memos: 1, attachments: 1 },
  actualCounts: { memos: 1, attachments: 1 },
  archiveFile: "archives/gen-complete.zip",
  sha256: "abc",
  size: 1234,
  warnings: [],
};

const setup = () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
  return { queryClient, wrapper };
};

describe("MemoExportBatchHistory", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.listHistory.mockResolvedValue({ generations: [interruptedGeneration, completeGeneration], runs: [] });
    mocks.inspectGeneration.mockResolvedValue({
      generationId: "gen-complete",
      archiveFile: "archives/gen-complete.zip",
      scopeUsername: "admin",
      manifestCounts: { memos: 1, attachments: 1 },
      actualCounts: { memos: 1, attachments: 1 },
      warnings: [],
      files: [
        {
          memoUid: "memo-001",
          recordPath: "memos/memo-001.json",
          contentPath: "memos/memo-001.md",
          attachments: [{ uid: "att-001", filename: "same-name.txt", path: "attachments/att-001/same-name.txt", size: 12 }],
        },
      ],
    });
    mocks.runBatch.mockResolvedValue({
      result: {
        run: {
          id: "run-next",
          queueId: "user:admin",
          username: "admin",
          status: "succeeded",
          startedAt: "2026-12-06T05:01:00Z",
          updatedAt: "2026-12-06T05:01:01Z",
          chunkSize: 100,
          totalItems: 5,
          remainingItems: 0,
          completedItems: 8,
          generationIds: [],
        },
        generations: [],
        remaining: [],
      },
    });
  });

  it("shows interrupted and complete history using reopened actual counts", async () => {
    const { wrapper } = setup();
    render(<MemoExportBatchHistory username="admin" />, { wrapper });

    expect(await screen.findByRole("heading", { name: "Nightly batch generations" })).toBeInTheDocument();
    expect(await screen.findByText("Interrupted")).toBeInTheDocument();
    expect(screen.getByText("Complete")).toBeInTheDocument();
    expect(screen.getByText("0 records reopened")).toBeInTheDocument();
    expect(screen.getByText("1 records reopened")).toBeInTheDocument();
    expect(screen.getByText("simulated ENOSPC")).toBeInTheDocument();

    const completeRow = screen.getByText("Complete").closest("li");
    expect(completeRow).not.toBeNull();
    fireEvent.click(within(completeRow as HTMLElement).getByRole("button", { name: "File list" }));
    expect(await screen.findByText("memo-001")).toBeInTheDocument();
    expect(screen.getByText("attachments/att-001/same-name.txt")).toBeInTheDocument();
    expect(mocks.inspectGeneration).toHaveBeenCalledWith("gen-complete");

    fireEvent.click(within(completeRow as HTMLElement).getByRole("button", { name: "Download" }));
    expect(mocks.download).toHaveBeenCalledWith(
      "/file/admin/export-batches/generations/gen-complete/download",
      "memos-export-batch-admin-gen-complete.zip",
    );
  });

  it("runs the remaining batch for the current administrator and refreshes history", async () => {
    const { wrapper } = setup();
    render(<MemoExportBatchHistory username="admin" />, { wrapper });

    await screen.findByText("Run batch now");
    fireEvent.click(screen.getByRole("button", { name: "Run batch now" }));

    await vi.waitFor(() => expect(mocks.runBatch).toHaveBeenCalledWith("admin", 0));
    await vi.waitFor(() => expect(mocks.toastAdd).toHaveBeenCalledWith(expect.objectContaining({ type: "success" })));
    expect(mocks.listHistory).toHaveBeenCalledTimes(2);
  });
});
