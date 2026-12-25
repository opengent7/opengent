import { Button } from "~/components/ui/button";
import { DialogFooter } from "~/components/ui/dialog";
import { Spinner } from "~/components/ui/spinner";

type FormDialogFooterProps = {
  cancelLabel: string;
  submitLabel: string;
  onCancel: () => void;
  onSubmit: () => void;
  disabled?: boolean;
  saving?: boolean;
};

export function FormDialogFooter({
  cancelLabel,
  submitLabel,
  onCancel,
  onSubmit,
  disabled = false,
  saving = false,
}: FormDialogFooterProps) {
  return (
    <DialogFooter>
      <Button variant="outline" disabled={saving} onClick={onCancel}>
        {cancelLabel}
      </Button>
      <Button disabled={disabled || saving} onClick={onSubmit}>
        {saving ? <Spinner data-icon="inline-start" /> : null}
        {submitLabel}
      </Button>
    </DialogFooter>
  );
}
