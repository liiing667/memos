import { timestampDate } from "@bufbuild/protobuf/wkt";
import { sortBy } from "lodash-es";
import { BellIcon } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import InboxBatchResultPanel from "@/components/Inbox/InboxBatchResultPanel";
import InboxBatchToolbar from "@/components/Inbox/InboxBatchToolbar";
import MemoCommentMessage from "@/components/Inbox/MemoCommentMessage";
import MemoMentionMessage from "@/components/Inbox/MemoMentionMessage";
import type { NotificationRowSelectionProps } from "@/components/Inbox/NotificationRowCheckbox";
import SpaceInvitationMessage from "@/components/Inbox/SpaceInvitationMessage";
import Placeholder from "@/components/Placeholder";
import { useAppSidebar } from "@/contexts/AppSidebarContext";
import { useNotificationBatch, useNotificationCrossTabSync } from "@/hooks/useNotificationBatch";
import { useNotifications } from "@/hooks/useUserQueries";
import { handleError } from "@/lib/error";
import { showErrorToast, toast } from "@/lib/toast";
import { UserNotification, UserNotification_Status, UserNotification_Type } from "@/types/proto/api/user_service_pb";
import { useTranslate } from "@/utils/i18n";

const Inboxes = () => {
  const t = useTranslate();
  const { inboxFilter: filter } = useAppSidebar();
  const { data: fetchedNotifications = [] } = useNotifications();
  const { batch, isRunning, execute, dismiss } = useNotificationBatch();
  const [selectedNames, setSelectedNames] = useState<ReadonlySet<string>>(() => new Set());

  useNotificationCrossTabSync();

  const allNotifications = useMemo(
    () =>
      sortBy(fetchedNotifications, (notification: UserNotification) => {
        return -((notification.createTime ? timestampDate(notification.createTime) : undefined)?.getTime() || 0);
      }),
    [fetchedNotifications],
  );

  const notifications = useMemo(() => {
    return allNotifications.filter((notification) => {
      if (filter === "unread") return notification.status === UserNotification_Status.UNREAD;
      if (filter === "archived") return notification.status === UserNotification_Status.ARCHIVED;
      return true;
    });
  }, [allNotifications, filter]);

  const unreadCount = useMemo(
    () => allNotifications.filter((notification) => notification.status === UserNotification_Status.UNREAD).length,
    [allNotifications],
  );

  const visibleNames = useMemo(() => notifications.map((notification) => notification.name), [notifications]);
  const selectedVisibleCount = useMemo(() => visibleNames.filter((name) => selectedNames.has(name)).length, [selectedNames, visibleNames]);
  const allVisibleSelected = visibleNames.length > 0 && selectedVisibleCount === visibleNames.length;
  const someVisibleSelected = selectedVisibleCount > 0 && selectedVisibleCount < visibleNames.length;

  // Selection belongs to the current unread snapshot. Leaving the unread filter
  // drops check state; a batch itself still retains its explicit frozen names.
  useEffect(() => {
    if (filter !== "unread") setSelectedNames(new Set());
  }, [filter]);

  // Refetches and successful writes remove archived rows from the unread view;
  // prune their checkboxes so stale selection cannot affect a later action.
  useEffect(() => {
    const visible = new Set(visibleNames);
    setSelectedNames((previous) => {
      const next = new Set([...previous].filter((name) => visible.has(name)));
      return next.size === previous.size ? previous : next;
    });
  }, [visibleNames]);

  const toggleSelection = useCallback((name: string, checked: boolean) => {
    setSelectedNames((previous) => {
      const next = new Set(previous);
      if (checked) next.add(name);
      else next.delete(name);
      return next;
    });
  }, []);

  const toggleAllVisible = useCallback(
    (checked: boolean) => {
      setSelectedNames((previous) => {
        const next = new Set(previous);
        for (const name of visibleNames) {
          if (checked) next.add(name);
          else next.delete(name);
        }
        return next;
      });
    },
    [visibleNames],
  );

  const runBatch = useCallback(
    async (names: readonly string[]) => {
      try {
        const result = await execute(names);
        if (!result) return;

        const retryableFailed = result.results.filter((item) => !item.ok && item.retryable !== false);
        if (result.results.every((item) => item.ok)) {
          toast.add({
            title: t("inbox.batch-success", { count: result.succeededCount }),
            type: "success",
          });
          setSelectedNames(new Set());
          dismiss();
          return;
        }

        if (retryableFailed.length > 0) {
          toast.add({
            title: t("inbox.batch-partial-toast", { succeeded: result.succeededCount, failed: retryableFailed.length }),
            type: "danger",
            timeout: 0,
          });
        } else {
          toast.add({ title: t("inbox.batch-partial-title"), type: "danger", timeout: 0 });
        }
        setSelectedNames(new Set(retryableFailed.map((item) => item.name)));
      } catch (error) {
        handleError(error, showErrorToast, { context: t("inbox.batch-context") });
      }
    },
    [dismiss, execute, t],
  );

  const handleArchiveSelected = useCallback(() => {
    void runBatch([...selectedNames]);
  }, [runBatch, selectedNames]);

  const handleArchiveAllVisible = useCallback(() => {
    // Capture the filtered row identities at click time. New notifications that
    // arrive while the request is in flight are not in this array.
    void runBatch(visibleNames);
  }, [runBatch, visibleNames]);

  const handleRetryFailed = useCallback(() => {
    if (!batch) return;
    void runBatch(batch.results.filter((result) => !result.ok && result.retryable !== false).map((result) => result.name));
  }, [batch, runBatch]);

  const getSelectionProps = useCallback(
    (notification: UserNotification): NotificationRowSelectionProps | undefined => {
      if (filter !== "unread") return undefined;
      const senderName = notification.senderUser?.displayName || notification.senderUser?.username || notification.name;
      return {
        checked: selectedNames.has(notification.name),
        disabled: isRunning,
        ariaLabel: t("inbox.select-notification", { name: senderName }),
        onChange: (checked) => toggleSelection(notification.name, checked),
      };
    },
    [filter, isRunning, selectedNames, t, toggleSelection],
  );

  return (
    <section className="@container w-full max-w-5xl min-h-full flex flex-col justify-start items-center sm:pt-3 md:pt-6 pb-8">
      <div className="w-full px-4 sm:px-6">
        <div className="w-full border border-mu-line flex flex-col justify-start items-start rounded-mu-xl bg-mu-canvas text-mu-text overflow-hidden">
          {/* Header */}
          <div className="w-full px-4 py-4 border-b border-mu-line">
            <div className="flex flex-row justify-between items-center">
              <div className="flex flex-row items-center gap-2">
                <BellIcon className="mu-icon w-5 h-auto text-mu-text-secondary" />
                <h1 className="mu-heading">{t("common.inbox")}</h1>
                {unreadCount > 0 && (
                  <span className="ml-1 px-2 py-0.5 mu-label-sm rounded-full bg-mu-primary text-mu-on-primary">{unreadCount}</span>
                )}
              </div>
            </div>
          </div>

          {filter === "unread" && notifications.length > 0 && (
            <InboxBatchToolbar
              visibleCount={notifications.length}
              selectedCount={selectedVisibleCount}
              allVisibleSelected={allVisibleSelected}
              someVisibleSelected={someVisibleSelected}
              running={isRunning}
              onToggleAllVisible={toggleAllVisible}
              onArchiveSelected={handleArchiveSelected}
              onArchiveAllVisible={handleArchiveAllVisible}
            />
          )}

          {batch && batch.results.some((result) => !result.ok) && (
            <InboxBatchResultPanel
              batch={batch}
              notifications={allNotifications}
              running={isRunning}
              onRetryFailed={handleRetryFailed}
              onDismiss={dismiss}
            />
          )}

          {/* Notifications List */}
          <div className="w-full">
            {notifications.length === 0 ? (
              <Placeholder
                scene="inbox"
                message={filter === "unread" ? t("inbox.no-unread") : filter === "archived" ? t("inbox.no-archived") : t("message.no-data")}
              />
            ) : (
              <div className="flex flex-col">
                {notifications.map((notification: UserNotification) => {
                  const selection = getSelectionProps(notification);
                  if (notification.type === UserNotification_Type.MEMO_COMMENT) {
                    return <MemoCommentMessage key={notification.name} notification={notification} selection={selection} />;
                  }
                  if (notification.type === UserNotification_Type.MEMO_MENTION) {
                    return <MemoMentionMessage key={notification.name} notification={notification} selection={selection} />;
                  }
                  if (notification.type === UserNotification_Type.SPACE_INVITATION) {
                    return <SpaceInvitationMessage key={notification.name} notification={notification} selection={selection} />;
                  }
                  return null;
                })}
              </div>
            )}
          </div>
        </div>
      </div>
    </section>
  );
};

export default Inboxes;
