import { Button, Checkbox } from "@usememos/ui";
import { ArchiveIcon, CheckCheckIcon } from "lucide-react";
import { useTranslate } from "@/utils/i18n";

interface InboxBatchToolbarProps {
  visibleCount: number;
  selectedCount: number;
  allVisibleSelected: boolean;
  someVisibleSelected: boolean;
  running: boolean;
  onToggleAllVisible: (checked: boolean) => void;
  onArchiveSelected: () => void;
  onArchiveAllVisible: () => void;
}

export default function InboxBatchToolbar({
  visibleCount,
  selectedCount,
  allVisibleSelected,
  someVisibleSelected,
  running,
  onToggleAllVisible,
  onArchiveSelected,
  onArchiveAllVisible,
}: InboxBatchToolbarProps) {
  const t = useTranslate();

  return (
    <div
      className="flex flex-wrap items-center gap-x-3 gap-y-2 border-b border-mu-line bg-mu-well/30 px-4 py-2.5"
      role="group"
      aria-label={t("inbox.batch-toolbar")}
    >
      <Checkbox
        size="sm"
        checked={allVisibleSelected}
        indeterminate={someVisibleSelected && !allVisibleSelected}
        disabled={running || visibleCount === 0}
        aria-label={t("inbox.select-all-unread", { count: visibleCount })}
        onCheckedChange={(checked) => onToggleAllVisible(Boolean(checked))}
      />
      <span className="mu-label-sm text-mu-text-secondary">{t("inbox.selected-count", { count: selectedCount })}</span>

      <div className="ms-auto flex flex-wrap items-center gap-2">
        <Button
          type="button"
          variant="neutral"
          size="sm"
          icon={<CheckCheckIcon />}
          disabled={running || visibleCount === 0}
          onClick={onArchiveAllVisible}
        >
          {t("inbox.archive-all-unread", { count: visibleCount })}
        </Button>
        <Button
          type="button"
          variant="primary"
          size="sm"
          icon={<ArchiveIcon />}
          loading={running}
          loadingLabel={t("inbox.archiving")}
          disabled={selectedCount === 0}
          onClick={onArchiveSelected}
        >
          {t("inbox.archive-selected", { count: selectedCount })}
        </Button>
      </div>
    </div>
  );
}
