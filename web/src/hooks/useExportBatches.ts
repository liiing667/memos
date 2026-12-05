import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { inspectExportBatchGeneration, listExportBatches, type RunExportBatchResponse, runExportBatch } from "@/lib/export-batches";

export const exportBatchKeys = {
  all: ["export-batches"] as const,
  history: () => [...exportBatchKeys.all, "history"] as const,
  inspection: (generationId: string) => [...exportBatchKeys.all, "inspection", generationId] as const,
};

export function useExportBatchHistory() {
  return useQuery({
    queryKey: exportBatchKeys.history(),
    queryFn: listExportBatches,
    staleTime: 5_000,
  });
}

export function useRunExportBatch() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (variables: { username?: string; chunkSize?: number }) => runExportBatch(variables.username, variables.chunkSize),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: exportBatchKeys.all });
    },
  });
}

export function useExportBatchInspection(generationId: string | null) {
  return useQuery({
    queryKey: exportBatchKeys.inspection(generationId ?? ""),
    queryFn: () => inspectExportBatchGeneration(generationId as string),
    enabled: generationId !== null,
  });
}

export type { RunExportBatchResponse };
