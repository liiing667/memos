import { Button } from "@usememos/ui";
import { AlertTriangleIcon, RotateCwIcon, XIcon } from "lucide-react";
import type { NotificationBatchState } from "@/hooks/useNotificationBatch";
import { cn } from "@/lib/utils";
import type { UserNotification } from "@/types/proto/api/user_service_pb";
import { useTranslate } from "@/utils/i18n";

interface InboxBatchResultPanelProps {
  batch: NotificationBatchState;
  notifications: UserNotification[];
  running: boolean;
  onRetryFailed: () => void;
  onDismiss: () => void;
}

function notificationLabel(notification: UserNotification | undefined, name: string): string {
  const sender = notification?.senderUser;
  return sender?.displayName || sender?.username || name;
}

export default function InboxBatchResultPanel({ batch, notifications, running, onRetryFailed, onDismiss }: InboxBatchResultPanelProps) {
  const t = useTranslate();
  const problemResults = batch.results.filter((result) => !result.ok);
  const retryableResults = problemResults.filter((result) => result.retryable !== false);
  if (problemResults.length === 0) return null;

  const notificationsByName = new Map(notifications.map((notification) => [notification.name, notification]));

  return (
    <section
      data-testid="inbox-batch-result"
      role="alert"
      className="border-b border-mu-danger/20 bg-mu-danger-soft/40 px-4 py-3"
      aria-label={t("inbox.batch-partial-title")}
    >
      <div className="flex flex-wrap items-start gap-3">
        <AlertTriangleIcon className="mu-icon mt-0.5 shrink-0 text-mu-danger" />
        <div className="min-w-0 flex-1">
          <p className="mu-label text-mu-danger">
            {t("inbox.batch-partial-summary", {
              succeeded: batch.succeededCount,
              failed: batch.failedCount,
              skipped: batch.skippedCount ?? 0,
            })}
          </p>
          <ul className="mt-2 flex max-h-36 flex-col gap-1.5 overflow-auto pr-1">
            {problemResults.map((result) => {
              const notification = notificationsByName.get(result.name);
              return (
                <li key={result.name} className="flex items-start gap-2">
                  <span className="mt-1 size-1 shrink-0 rounded-full bg-mu-danger" aria-hidden />
                  <div className="min-w-0">
                    <p className="mu-label-sm truncate text-mu-text">{notificationLabel(notification, result.name)}</p>
                    <p className={cn("mu-caption text-mu-text-secondary")}>{result.message || t("inbox.batch-item-failed")}</p>
                  </div>
                </li>
              );
            })}
          </ul>
        </div>
        <div className="flex shrink-0 items-center gap-2">
          {retryableResults.length > 0 && (
            <Button
              type="button"
              variant="danger"
              size="sm"
              icon={<RotateCwIcon />}
              loading={running}
              loadingLabel={t("inbox.retrying")}
              data-testid="inbox-retry-failed"
              onClick={onRetryFailed}
            >
              {t("inbox.retry-failed", { count: retryableResults.length })}
            </Button>
          )}
          <Button
            type="button"
            variant="ghost"
            size="sm"
            icon={<XIcon />}
            aria-label={t("inbox.dismiss-batch-result")}
            onClick={onDismiss}
          />
        </div>
      </div>
    </section>
  );
}
