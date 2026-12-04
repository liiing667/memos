import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";
import useCurrentUser from "@/hooks/useCurrentUser";
import { userKeys } from "@/hooks/useUserQueries";
import { type BatchUpdateNotificationsResponse, batchArchiveNotifications } from "@/lib/notification-batch";
import { publishNotificationChanged, subscribeNotificationChanges } from "@/lib/notification-sync";
import { UserNotification, UserNotification_Status } from "@/types/proto/api/user_service_pb";

export interface NotificationBatchState extends BatchUpdateNotificationsResponse {
  id: string;
  /** The exact frozen resource-name snapshot for this batch; retries derive from failed results. */
  names: string[];
  running: boolean;
}

function createBatchId(): string {
  return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

/** Runs one archived-notification batch and keeps its per-item retryable result set. */
export function useNotificationBatch() {
  const queryClient = useQueryClient();
  const currentUser = useCurrentUser();
  const [batch, setBatch] = useState<NotificationBatchState | undefined>(undefined);
  const [isRunning, setIsRunning] = useState(false);
  const runningRef = useRef(false);

  const execute = useCallback(
    async (names: readonly string[]): Promise<NotificationBatchState | undefined> => {
      const snapshot = [...new Set(names.filter((name) => name.trim().length > 0))];
      if (!currentUser?.name || snapshot.length === 0 || runningRef.current) {
        return undefined;
      }

      runningRef.current = true;
      setIsRunning(true);
      const id = createBatchId();
      try {
        const response = await batchArchiveNotifications(currentUser.name, snapshot);
        const archivedNames = new Set(response.results.filter((result) => result.ok).map((result) => result.name));
        queryClient.setQueryData<UserNotification[]>(userKeys.notifications(), (current) =>
          (current ?? []).map((notification) =>
            archivedNames.has(notification.name) ? { ...notification, status: UserNotification_Status.ARCHIVED } : notification,
          ),
        );
        publishNotificationChanged();
        void queryClient.invalidateQueries({ queryKey: userKeys.notifications() });

        const nextBatch: NotificationBatchState = { id, names: snapshot, running: false, ...response };
        setBatch(nextBatch);
        return nextBatch;
      } finally {
        runningRef.current = false;
        setIsRunning(false);
      }
    },
    [currentUser?.name, queryClient],
  );

  const dismiss = useCallback(() => setBatch(undefined), []);

  return {
    batch,
    isRunning,
    execute,
    dismiss,
  };
}

/** Refetches the shared notification query when another tab commits a batch or single write. */
export function useNotificationCrossTabSync(): void {
  const queryClient = useQueryClient();

  useEffect(() => {
    return subscribeNotificationChanges(() => {
      void queryClient.invalidateQueries({ queryKey: userKeys.notifications() });
    });
  }, [queryClient]);
}
