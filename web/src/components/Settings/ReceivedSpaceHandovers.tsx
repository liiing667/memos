import { Button, List } from "@usememos/ui";
import { ShieldCheckIcon } from "lucide-react";
import SpaceMark from "@/components/SpaceMark";
import {
  useAcceptSpaceHandover,
  useRejectSpaceHandover,
  useUserSpaceHandovers,
} from "@/hooks/useSpaceQueries";
import { handleError } from "@/lib/error";
import { extractSpaceUidFromName } from "@/lib/space-display";
import { showErrorToast, toast } from "@/lib/toast";
import { SpaceHandover_Status } from "@/types/proto/api/space_service_pb";
import { useTranslate } from "@/utils/i18n";

interface Props {
  viewerName: string;
}

/**
 * Pending admin handovers addressed to the current user, shown on the Spaces
 * settings overview so the successor has a second window besides the inbox.
 */
const ReceivedSpaceHandovers = ({ viewerName }: Props) => {
  const t = useTranslate();
  const handoversQuery = useUserSpaceHandovers(viewerName);
  const acceptHandover = useAcceptSpaceHandover(viewerName);
  const rejectHandover = useRejectSpaceHandover(viewerName);
  const handovers = (handoversQuery.data ?? []).filter((handover) => handover.status === SpaceHandover_Status.PENDING);

  if (handoversQuery.isLoading || handovers.length === 0) {
    return null;
  }

  const handleAccept = async (name: string, spaceTitle: string, spaceUid: string) => {
    try {
      await acceptHandover.mutateAsync({ name });
      toast.add({ title: t("setting.spaces.handover-accept-success", { space: `${spaceTitle} (${spaceUid})` }), type: "success" });
    } catch (error) {
      handleError(error, showErrorToast, { context: "Accept space handover" });
    }
  };

  const handleReject = async (name: string) => {
    try {
      await rejectHandover.mutateAsync({ name });
      toast.add({ title: t("setting.spaces.handover-reject-success"), type: "success" });
    } catch (error) {
      handleError(error, showErrorToast, { context: "Reject space handover" });
    }
  };

  return (
    <section aria-labelledby="space-handovers-heading" className="space-y-2.5">
      <div className="flex items-center justify-between">
        <h4 id="space-handovers-heading" className="mu-label inline-flex items-center gap-1.5">
          <ShieldCheckIcon className="mu-icon-sm text-mu-primary" />
          {t("setting.spaces.received-handovers")}
        </h4>
        <span className="mu-caption text-mu-text-secondary">
          {t("setting.spaces.pending-count", { count: handovers.length })}
        </span>
      </div>
      <List.Root aria-labelledby="space-handovers-heading">
        {handovers.map((handover) => {
          const space = handover.spaceDetail;
          const uid = space ? extractSpaceUidFromName(space.name) : "";
          const title = space?.title || t("setting.spaces.label");
          const busy = acceptHandover.isPending || rejectHandover.isPending;
          return (
            <List.Item key={handover.name} className="flex flex-col gap-3 sm:flex-row sm:items-center">
              <div className="flex min-w-0 flex-1 items-center gap-3">
                <SpaceMark icon={space?.icon} size="lg" />
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2">
                    <p className="truncate mu-label">{title}</p>
                    <span className="mu-caption text-mu-text-secondary/70">{uid}</span>
                  </div>
                  <p className="mt-0.5 truncate mu-caption text-mu-text-secondary">
                    {t("setting.spaces.received-handover-description")}
                  </p>
                </div>
              </div>
              <div className="flex shrink-0 items-center justify-end gap-2">
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={busy}
                  aria-label={`${t("setting.spaces.decline")} ${title} (${uid})`}
                  onClick={() => void handleReject(handover.name)}
                >
                  {t("setting.spaces.decline")}
                </Button>
                <Button
                  variant="neutral"
                  size="sm"
                  disabled={busy}
                  aria-label={`${t("setting.spaces.accept")} ${title} (${uid})`}
                  onClick={() => void handleAccept(handover.name, title, uid)}
                >
                  {t("setting.spaces.accept")}
                </Button>
              </div>
            </List.Item>
          );
        })}
      </List.Root>
    </section>
  );
};

export default ReceivedSpaceHandovers;
