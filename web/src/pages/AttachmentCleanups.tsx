import { Badge, Button, buttonClasses } from "@usememos/ui";
import {
  ArrowLeftIcon,
  CheckCircle2Icon,
  FileIcon,
  ListChecksIcon,
  LockIcon,
  RefreshCwIcon,
  RotateCwIcon,
} from "lucide-react";
import { useState } from "react";
import { Link } from "react-router-dom";
import { AttachmentLibraryErrorState } from "@/components/AttachmentLibrary";
import { useAttachmentCleanupTasks, useRetryAttachmentCleanupTask } from "@/hooks/useAttachmentCleanupQueries";
import i18n from "@/i18n";
import type { AttachmentCleanupTask, AttachmentCleanupStatus } from "@/lib/attachment-cleanup";
import { handleError } from "@/lib/error";
import { showErrorToast, toast } from "@/lib/toast";
import { ROUTES } from "@/router/routes";
import { formatFileSize, getFileTypeLabel } from "@/utils/format";
import { useTranslate, type Translations } from "@/utils/i18n";

type CleanupFilter = "all" | "failed" | "blocked" | "succeeded";

const CLEANUP_FILTERS: Array<{ id: CleanupFilter; labelKey: Translations }> = [
  { id: "all", labelKey: "attachment-cleanup.filter.all" },
  { id: "failed", labelKey: "attachment-cleanup.filter.failed" },
  { id: "blocked", labelKey: "attachment-cleanup.filter.blocked" },
  { id: "succeeded", labelKey: "attachment-cleanup.filter.succeeded" },
];

const STATUS_META: Record<
  AttachmentCleanupStatus,
  { labelKey: Translations; tone: "neutral" | "danger" | "success" | "warning" | "outline" }
> = {
  PENDING: { labelKey: "attachment-cleanup.status.pending", tone: "neutral" },
  RUNNING: { labelKey: "attachment-cleanup.status.running", tone: "neutral" },
  FAILED: { labelKey: "attachment-cleanup.status.failed", tone: "danger" },
  SUCCEEDED: { labelKey: "attachment-cleanup.status.succeeded", tone: "success" },
  BLOCKED: { labelKey: "attachment-cleanup.status.blocked", tone: "warning" },
};

const isRetryableStatus = (status: AttachmentCleanupStatus) =>
  status === "FAILED" || status === "PENDING" || status === "RUNNING";

const formatTaskTime = (timestampSeconds: number, language: string) =>
  new Date(timestampSeconds * 1000).toLocaleString(language, {
    month: "short",
    day: "numeric",
    year: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });

const CleanupTaskRow = ({ task, language }: { task: AttachmentCleanupTask; language: string }) => {
  const t = useTranslate();
  const retryMutation = useRetryAttachmentCleanupTask();
  const statusMeta = STATUS_META[task.status] ?? STATUS_META.PENDING;
  const retryable = isRetryableStatus(task.status);

  const handleRetry = async () => {
    try {
      const updated = await retryMutation.mutateAsync(task.uid);
      if (updated.status === "SUCCEEDED") {
        toast.add({ title: t("attachment-cleanup.retry-success"), type: "success" });
      } else if (updated.status === "BLOCKED") {
        toast.add({ title: t("attachment-cleanup.blocked-toast"), timeout: 8000 });
      }
    } catch (error) {
      handleError(error, showErrorToast, {
        context: "Retry attachment cleanup",
        fallbackMessage: t("attachment-cleanup.retry-failed"),
      });
    }
  };

  return (
    <article className="flex items-start gap-3 rounded-[18px] border border-mu-line/60 bg-mu-canvas/90 p-4">
      <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-mu-lg bg-mu-well/45 text-mu-text-secondary">
        <FileIcon className="mu-icon" aria-hidden="true" />
      </div>

      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="min-w-0 truncate mu-label text-mu-text" title={task.filename}>
            {task.filename || task.attachmentUid}
          </span>
          <Badge size="xs" tone={statusMeta.tone}>
            {t(statusMeta.labelKey)}
          </Badge>
        </div>

        <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 mu-caption text-mu-text-secondary">
          <span>{getFileTypeLabel(task.mimeType)}</span>
          {task.size > 0 && <span>{formatFileSize(task.size)}</span>}
          <span>{task.storageType === "S3" ? t("attachment-cleanup.storage-s3") : t("attachment-cleanup.storage-local")}</span>
          <span>{t("attachment-cleanup.created-at", { time: formatTaskTime(task.createdAt, language) })}</span>
          {task.attempts > 0 && <span>{t("attachment-cleanup.attempts", { count: task.attempts })}</span>}
        </div>

        {task.lastError && task.status !== "SUCCEEDED" && (
          <p className="mt-2 break-words mu-caption text-mu-danger" title={task.lastError}>
            {task.lastError}
          </p>
        )}

        {task.status === "BLOCKED" && (
          <p className="mt-2 flex items-center gap-1.5 mu-caption text-mu-warning">
            <LockIcon className="mu-icon-xs" aria-hidden="true" />
            {t("attachment-cleanup.new-reference")}
          </p>
        )}
      </div>

      <div className="flex shrink-0 items-center gap-2">
        {task.status === "SUCCEEDED" && (
          <Badge tone="success" icon={<CheckCircle2Icon />}>
            {t("attachment-cleanup.done")}
          </Badge>
        )}
        {task.status === "BLOCKED" && (
          <Badge tone="warning" icon={<LockIcon />}>
            {t("attachment-cleanup.reference-protected")}
          </Badge>
        )}
        {retryable && (
          <Button
            size="sm"
            variant="neutral"
            onClick={() => void handleRetry()}
            loading={retryMutation.isPending}
            loadingLabel={t("attachment-cleanup.retrying")}
            icon={<RotateCwIcon />}
          >
            {t("attachment-cleanup.retry")}
          </Button>
        )}
      </div>
    </article>
  );
};

const AttachmentCleanups = () => {
  const t = useTranslate();
  const [filter, setFilter] = useState<CleanupFilter>("all");
  const { data, error, isError, isFetching, isLoading, refetch } = useAttachmentCleanupTasks();
  const tasks = data?.tasks ?? [];

  const failedCount = tasks.filter((task) => isRetryableStatus(task.status)).length;
  const blockedCount = tasks.filter((task) => task.status === "BLOCKED").length;
  const succeededCount = tasks.filter((task) => task.status === "SUCCEEDED").length;
  const counts: Record<CleanupFilter, number> = {
    all: tasks.length,
    failed: failedCount,
    blocked: blockedCount,
    succeeded: succeededCount,
  };

  const visibleTasks = tasks.filter((task) => {
    if (filter === "all") return true;
    if (filter === "failed") return isRetryableStatus(task.status);
    return task.status === filter.toUpperCase();
  });

  return (
    <section className="@container min-h-full w-full pb-10 pt-3 md:pt-6">
      <div className="mx-auto flex w-full max-w-5xl flex-col gap-5 px-4 sm:px-6">
        <div className="flex flex-col gap-4 sm:flex-row sm:items-start sm:justify-between">
          <div className="min-w-0">
            <div className="flex items-center gap-2">
              <Link
                to={ROUTES.ATTACHMENTS}
                aria-label={t("attachment-cleanup.back-to-library")}
                className={buttonClasses({ variant: "ghost", size: "sm", iconOnly: true })}
              >
                <ArrowLeftIcon className="mu-icon" aria-hidden="true" />
              </Link>
              <h1 className="mu-title text-mu-text">{t("attachment-cleanup.title")}</h1>
            </div>
            <p className="mt-2 max-w-2xl mu-body text-mu-text-secondary">{t("attachment-cleanup.description")}</p>
          </div>
          <Button
            variant="neutral"
            onClick={() => void refetch()}
            loading={isFetching}
            loadingLabel={t("attachment-cleanup.refreshing")}
            icon={<RefreshCwIcon />}
          >
            {t("attachment-cleanup.refresh")}
          </Button>
        </div>

        {failedCount > 0 && (
          <div className="flex flex-col gap-1 rounded-mu-xl border border-mu-warning/30 bg-mu-warning-soft p-4 sm:flex-row sm:items-center sm:justify-between">
            <p className="mu-body text-mu-text">
              {t("attachment-cleanup.failed-summary", { count: failedCount })}
            </p>
            <Button
              variant="neutral"
              size="sm"
              onClick={() => setFilter("failed")}
              icon={<ListChecksIcon />}
            >
              {t("attachment-cleanup.view-failed")}
            </Button>
          </div>
        )}

        <div className="flex flex-wrap gap-2" role="group" aria-label={t("attachment-cleanup.filter-label")}>
          {CLEANUP_FILTERS.map((option) => (
            <Button
              key={option.id}
              size="sm"
              variant={filter === option.id ? "primary" : "neutral"}
              aria-pressed={filter === option.id}
              onClick={() => setFilter(option.id)}
            >
              {t(option.labelKey)} ({counts[option.id]})
            </Button>
          ))}
        </div>

        {isError ? (
          <AttachmentLibraryErrorState error={error instanceof Error ? error : undefined} onRetry={() => void refetch()} />
        ) : isLoading ? (
          <div className="space-y-3" aria-busy="true">
            {Array.from({ length: 4 }).map((_, index) => (
              <div key={index} className="h-24 animate-pulse rounded-[18px] border border-mu-line/60 bg-mu-canvas/90" />
            ))}
          </div>
        ) : visibleTasks.length === 0 ? (
          <div className="flex flex-col items-center gap-3 rounded-[20px] border border-dashed border-mu-line/70 bg-mu-canvas/60 px-6 py-16 text-center">
            <span className="flex h-12 w-12 items-center justify-center rounded-mu-xl bg-mu-well/45 text-mu-text-secondary">
              <ListChecksIcon className="mu-icon" aria-hidden="true" />
            </span>
            <h2 className="mu-label text-mu-text">{t("attachment-cleanup.empty-title")}</h2>
            <p className="max-w-md mu-body text-mu-text-secondary">{t("attachment-cleanup.empty-description")}</p>
            <Link to={ROUTES.ATTACHMENTS} className={buttonClasses({ variant: "neutral" })}>
              {t("attachment-cleanup.back-to-library")}
            </Link>
          </div>
        ) : (
          <div className="space-y-3">
            {visibleTasks.map((task) => (
              <CleanupTaskRow key={task.name} task={task} language={i18n.language} />
            ))}
          </div>
        )}

        {!isLoading && !isError && tasks.length > 0 && (
          <p className="text-center mu-caption text-mu-text-secondary">
            {t("attachment-cleanup.total-count", { count: tasks.length, blocked: blockedCount, succeeded: succeededCount })}
          </p>
        )}
      </div>
    </section>
  );
};

export default AttachmentCleanups;
