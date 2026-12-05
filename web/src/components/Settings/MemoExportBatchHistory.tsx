import { Badge, Button, Spinner } from "@usememos/ui";
import dayjs from "dayjs";
import { DownloadIcon, FolderOpenIcon, PlayIcon, RefreshCwIcon } from "lucide-react";
import { useState } from "react";
import { useExportBatchHistory, useExportBatchInspection, useRunExportBatch } from "@/hooks/useExportBatches";
import { downloadFileFromUrl } from "@/lib/browser";
import { getErrorMessage } from "@/lib/error";
import { type ExportBatchGeneration, type ExportBatchStatus, exportBatchGenerationDownloadUrl } from "@/lib/export-batches";
import { showErrorToast, toast } from "@/lib/toast";
import { formatFileSize } from "@/utils/format";
import { type Translations, useTranslate } from "@/utils/i18n";
import SettingGroup from "./SettingGroup";
import { SettingList, SettingListItem } from "./SettingList";

const statusTone = (status: ExportBatchStatus): "success" | "warning" | "danger" | "neutral" => {
  if (status === "succeeded") return "success";
  if (status === "interrupted" || status === "failed") return "danger";
  if (status === "running") return "warning";
  return "neutral";
};

const statusLabelKey: Record<ExportBatchStatus, Translations> = {
  running: "setting.memo-export.batch-status-running",
  succeeded: "setting.memo-export.batch-status-succeeded",
  interrupted: "setting.memo-export.batch-status-interrupted",
  failed: "setting.memo-export.batch-status-failed",
};

const GenerationFileList = ({ generationId }: { generationId: string }) => {
  const t = useTranslate();
  const inspectionQuery = useExportBatchInspection(generationId);

  if (inspectionQuery.isLoading) {
    return (
      <div className="flex items-center gap-2 rounded-mu-md border border-mu-line bg-mu-surface px-3 py-2 mu-caption text-mu-text-secondary">
        <Spinner size="sm" />
        {t("setting.memo-export.batch-inspect-loading")}
      </div>
    );
  }

  if (inspectionQuery.isError || !inspectionQuery.data) {
    return (
      <p className="rounded-mu-md border border-mu-line px-3 py-2 mu-caption text-mu-danger">
        {t("setting.memo-export.batch-inspect-failed")}
      </p>
    );
  }

  const inspection = inspectionQuery.data;
  return (
    <div className="flex min-w-0 flex-col gap-2 rounded-mu-md border border-mu-line bg-mu-surface px-3 py-2">
      {inspection.warnings.length > 0 && (
        <ul className="flex flex-col gap-1 mu-caption text-mu-warning">
          {inspection.warnings.map((warning) => (
            <li key={warning}>{warning}</li>
          ))}
        </ul>
      )}
      <ul className="flex min-w-0 flex-col gap-2">
        {inspection.files.map((file) => (
          <li key={file.memoUid} className="flex min-w-0 flex-col gap-1">
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <FolderOpenIcon className="mu-icon-sm shrink-0 text-mu-text-secondary" aria-hidden />
              <span className="font-mono mu-body text-mu-text">{file.memoUid}</span>
              <span className="min-w-0 break-all mu-caption text-mu-text-secondary">{file.contentPath}</span>
            </div>
            {file.attachments.length > 0 && (
              <ul className="ml-5 flex min-w-0 flex-col gap-1 border-l border-mu-line pl-3">
                {file.attachments.map((attachment) => (
                  <li
                    key={`${attachment.uid}-${attachment.path ?? attachment.filename}`}
                    className="flex min-w-0 flex-wrap items-baseline gap-x-2 mu-caption text-mu-text-secondary"
                  >
                    <span className="text-mu-text">{attachment.filename}</span>
                    {attachment.path && <span className="min-w-0 break-all font-mono">{attachment.path}</span>}
                    <span className="shrink-0 tabular-nums">{formatFileSize(attachment.size)}</span>
                  </li>
                ))}
              </ul>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
};

interface GenerationRowProps {
  generation: ExportBatchGeneration;
  selected: boolean;
  onToggleFiles: (id: string) => void;
}

const GenerationRow = ({ generation, selected, onToggleFiles }: GenerationRowProps) => {
  const t = useTranslate();
  const manifestMemos = generation.manifestCounts?.memos ?? generation.plannedCounts.memos;
  const countMismatch = generation.status === "succeeded" && manifestMemos !== generation.actualCounts.memos;

  const handleDownload = () => {
    downloadFileFromUrl(exportBatchGenerationDownloadUrl(generation.id), `memos-export-batch-${generation.username}-${generation.id}.zip`);
  };

  return (
    <li className="flex min-w-0 flex-col gap-2 rounded-mu-lg border border-mu-line bg-mu-surface p-3">
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <Badge size="xs" tone={statusTone(generation.status)}>
          {t(statusLabelKey[generation.status])}
        </Badge>
        <span className="mu-label text-mu-text">
          {generation.username} · #{generation.sequence}
        </span>
        <span className="mu-caption text-mu-text-secondary">{dayjs(generation.startedAt).format("YYYY-MM-DD HH:mm:ss")}</span>
        <div className="ml-auto flex flex-wrap items-center gap-1">
          <Button variant="ghost" size="sm" onClick={() => onToggleFiles(generation.id)} aria-expanded={selected}>
            {selected ? t("setting.memo-export.batch-hide-files") : t("setting.memo-export.batch-files")}
          </Button>
          {generation.status === "succeeded" && (
            <Button variant="neutral" size="sm" onClick={handleDownload} icon={<DownloadIcon className="mu-icon-sm" />}>
              {t("setting.memo-export.batch-download")}
            </Button>
          )}
        </div>
      </div>
      <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1 mu-caption text-mu-text-secondary">
        <span>{t("setting.memo-export.batch-actual-memos", { count: generation.actualCounts.memos })}</span>
        <span>{t("setting.memo-export.batch-actual-attachments", { count: generation.actualCounts.attachments })}</span>
        {generation.size !== undefined && generation.size > 0 && <span className="tabular-nums">{formatFileSize(generation.size)}</span>}
        {countMismatch && (
          <span className="text-mu-warning">
            {t("setting.memo-export.batch-manifest-mismatch", { manifest: manifestMemos, actual: generation.actualCounts.memos })}
          </span>
        )}
      </div>
      {generation.error && <p className="min-w-0 break-all mu-caption text-mu-danger">{generation.error}</p>}
      {selected && generation.status === "succeeded" && <GenerationFileList generationId={generation.id} />}
    </li>
  );
};

const MemoExportBatchHistory = ({ username }: { username: string }) => {
  const t = useTranslate();
  const historyQuery = useExportBatchHistory();
  const runMutation = useRunExportBatch();
  const [selectedGenerationId, setSelectedGenerationId] = useState<string | null>(null);

  const generations = historyQuery.data?.generations ?? [];

  const handleRun = async () => {
    try {
      const response = await runMutation.mutateAsync({ username, chunkSize: 0 });
      const run = response.result.run;
      const lastGeneration = response.result.generations.at(-1);
      setSelectedGenerationId(lastGeneration?.id ?? null);
      if (run.status === "succeeded") {
        toast.add({ title: t("setting.memo-export.batch-run-success", { count: run.completedItems }), type: "success" });
      } else {
        toast.add({ title: t("setting.memo-export.batch-run-interrupted"), type: "danger", timeout: 0 });
      }
    } catch (error) {
      showErrorToast(getErrorMessage(error, t("setting.memo-export.batch-run-failed")));
    }
  };

  const toggleFiles = (id: string) => {
    setSelectedGenerationId((current) => (current === id ? null : id));
  };

  return (
    <SettingGroup title={t("setting.memo-export.batch-title")} description={t("setting.memo-export.batch-description")}>
      <SettingList>
        <SettingListItem
          label={t("setting.memo-export.batch-run-label")}
          description={t("setting.memo-export.batch-run-detail", { username })}
        >
          <div className="flex items-center gap-2">
            <Button
              variant="ghost"
              size="sm"
              onClick={() => void historyQuery.refetch()}
              disabled={historyQuery.isFetching}
              icon={<RefreshCwIcon className={historyQuery.isFetching ? "mu-icon-sm animate-spin" : "mu-icon-sm"} />}
            >
              {t("setting.memo-export.batch-refresh")}
            </Button>
            <Button
              variant="primary"
              disabled={runMutation.isPending}
              onClick={() => void handleRun()}
              icon={runMutation.isPending ? <Spinner size="sm" /> : <PlayIcon className="mu-icon-sm" />}
            >
              {runMutation.isPending ? t("setting.memo-export.batch-running") : t("setting.memo-export.batch-run-action")}
            </Button>
          </div>
        </SettingListItem>
      </SettingList>

      {historyQuery.isError && <p className="mu-body text-mu-danger">{t("setting.memo-export.batch-history-load-failed")}</p>}
      {!historyQuery.isLoading && generations.length === 0 && !historyQuery.isError && (
        <div className="rounded-mu-lg border border-dashed border-mu-line px-4 py-6 text-center mu-caption text-mu-text-secondary">
          {t("setting.memo-export.batch-empty")}
        </div>
      )}
      {generations.length > 0 && (
        <ul className="flex min-w-0 flex-col gap-2" aria-label={t("setting.memo-export.batch-title")}>
          {generations.map((generation) => (
            <GenerationRow
              key={generation.id}
              generation={generation}
              selected={selectedGenerationId === generation.id}
              onToggleFiles={toggleFiles}
            />
          ))}
        </ul>
      )}
    </SettingGroup>
  );
};

export default MemoExportBatchHistory;
