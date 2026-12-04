import { Checkbox } from "@usememos/ui";
import { cn } from "@/lib/utils";

export interface NotificationRowSelectionProps {
  checked: boolean;
  disabled?: boolean;
  ariaLabel: string;
  onChange: (checked: boolean) => void;
}

interface NotificationRowCheckboxProps extends NotificationRowSelectionProps {
  className?: string;
}

export default function NotificationRowCheckbox({ checked, disabled, ariaLabel, className, onChange }: NotificationRowCheckboxProps) {
  return (
    <Checkbox
      size="sm"
      checked={checked}
      disabled={disabled}
      aria-label={ariaLabel}
      className={cn("mt-1.5 shrink-0", className)}
      onCheckedChange={(value) => onChange(Boolean(value))}
    />
  );
}
