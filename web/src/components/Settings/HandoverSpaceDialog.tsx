import { Button, Dialog, Field, Select } from "@usememos/ui";
import { ShieldCheckIcon } from "lucide-react";
import { useEffect, useState } from "react";
import UserAvatar from "@/components/UserAvatar";
import { useCreateSpaceHandover } from "@/hooks/useSpaceQueries";
import { handleError } from "@/lib/error";
import { extractUsernameFromName } from "@/lib/resource-names";
import { showErrorToast, toast } from "@/lib/toast";
import type { Space, SpaceMember } from "@/types/proto/api/space_service_pb";
import type { User } from "@/types/proto/api/user_service_pb";
import { useTranslate } from "@/utils/i18n";

export interface HandoverCandidate {
  member: SpaceMember;
  user?: User;
}

interface Props {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  space: Space;
  viewerName: string;
  candidates: HandoverCandidate[];
}

const HandoverSpaceDialog = ({ open, onOpenChange, space, viewerName, candidates }: Props) => {
  const t = useTranslate();
  const createHandover = useCreateSpaceHandover(viewerName);
  const [selectedUser, setSelectedUser] = useState("");

  useEffect(() => {
    if (!open) {
      setSelectedUser("");
    }
  }, [open]);

  // Default to the first eligible member so the trigger always shows a choice,
  // matching the repository's controlled Select usage.
  useEffect(() => {
    if (open && !selectedUser && candidates.length > 0) {
      setSelectedUser(candidates[0].member.user);
    }
  }, [open, selectedUser, candidates]);

  const handleOpenChange = (nextOpen: boolean) => {
    if (!nextOpen && createHandover.isPending) {
      return;
    }
    onOpenChange(nextOpen);
  };

  const selectedCandidate = candidates.find((candidate) => candidate.member.user === selectedUser);

  const handleSubmit = async () => {
    if (!selectedUser || createHandover.isPending) {
      return;
    }
    const username = extractUsernameFromName(selectedUser);
    try {
      await createHandover.mutateAsync({ parent: space.name, toUser: selectedUser });
      toast.add({ title: t("setting.spaces.handover-success", { username }), type: "success" });
      onOpenChange(false);
    } catch (error) {
      handleError(error, showErrorToast, { context: "Create space handover" });
    }
  };

  const options = candidates.map((candidate) => {
    const username = extractUsernameFromName(candidate.member.user);
    return {
      value: candidate.member.user,
      label: candidate.user?.displayName || `@${username}`,
      username,
      avatarUrl: candidate.user?.avatarUrl,
    };
  });

  return (
    <Dialog.Root open={open} onOpenChange={handleOpenChange}>
      <Dialog.Popup data-critical-surface="handover-dialog" closeLabel={t("common.close")}>
        <div className="grid gap-4">
          <Dialog.Title>
            <span className="inline-flex items-center gap-2">
              <ShieldCheckIcon className="mu-icon text-mu-primary" />
              {t("setting.spaces.handover-dialog-title", { space: space.title })}
            </span>
          </Dialog.Title>
          <Dialog.Description>{t("setting.spaces.handover-description")}</Dialog.Description>

          <Field.Root>
            <Field.Label>{t("setting.spaces.handover-target-label")}</Field.Label>
            {options.length === 0 ? (
              <p className="mu-caption rounded-mu-lg border border-dashed border-mu-line px-3 py-4 text-center text-mu-text-secondary">
                {t("setting.spaces.handover-no-eligible-members")}
              </p>
            ) : (
              <Select.Root
                value={selectedUser}
                items={options.map((option) => ({ value: option.value, label: option.label }))}
                onValueChange={(value) => setSelectedUser(String(value ?? ""))}
              >
                <Select.Trigger className="w-full" aria-label={t("setting.spaces.handover-target-label")}>
                  <Select.Value />
                </Select.Trigger>
                <Select.Popup align="start" className="max-h-72">
                  {options.map((option) => (
                    <Select.Item key={option.value} value={option.value}>
                      <span className="flex items-center gap-2">
                        <UserAvatar className="size-6" avatarUrl={option.avatarUrl} name={option.label} />
                        <span className="min-w-0">
                          <span className="block truncate">{option.label}</span>
                          <span className="block truncate mu-caption text-mu-text-secondary">@{option.username}</span>
                        </span>
                      </span>
                    </Select.Item>
                  ))}
                </Select.Popup>
              </Select.Root>
            )}
            {selectedCandidate?.user ? (
              <p className="mu-caption text-mu-text-secondary">
                {t("setting.spaces.handover-target-hint", { username: selectedCandidate.user.username })}
              </p>
            ) : null}
          </Field.Root>

          <Dialog.Footer>
            <Button type="button" variant="ghost" disabled={createHandover.isPending} onClick={() => onOpenChange(false)}>
              {t("common.cancel")}
            </Button>
            <Button variant="primary" disabled={!selectedUser || createHandover.isPending} onClick={() => void handleSubmit()}>
              {t("setting.spaces.handover-submit")}
            </Button>
          </Dialog.Footer>
        </div>
      </Dialog.Popup>
    </Dialog.Root>
  );
};

export default HandoverSpaceDialog;
