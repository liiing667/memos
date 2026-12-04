import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { attachmentKeys } from "@/hooks/useAttachmentQueries";
import { userKeys } from "@/hooks/useUserQueries";
import { attachmentCleanupApi } from "@/lib/attachment-cleanup";

export const attachmentCleanupKeys = {
  all: ["attachment-cleanup-tasks"] as const,
  list: () => [...attachmentCleanupKeys.all, "list"] as const,
  detail: (uid: string) => [...attachmentCleanupKeys.all, "detail", uid] as const,
};

export function useAttachmentCleanupTasks() {
  return useQuery({
    queryKey: attachmentCleanupKeys.list(),
    queryFn: () => attachmentCleanupApi.list({ pageSize: 100 }),
    // Cleanup state is operational and small; keep it fresh across tabs and
    // window focus so a retry in one tab is reflected when another tab returns.
    staleTime: 0,
    refetchOnWindowFocus: true,
    refetchInterval: 10_000,
  });
}

export function useRetryAttachmentCleanupTask() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: (taskUid: string) => attachmentCleanupApi.retry(taskUid),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: attachmentCleanupKeys.all });
      void queryClient.invalidateQueries({ queryKey: attachmentKeys.lists() });
      void queryClient.invalidateQueries({ queryKey: userKeys.stats() });
    },
    onError: () => {
      void queryClient.invalidateQueries({ queryKey: attachmentCleanupKeys.all });
    },
  });
}
