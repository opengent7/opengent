import { EyeIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { useImageReadOnly } from "~/features/custom-images/useImageAccess";

export function ImageReadOnlyNote({ className }: { className?: string }) {
  const { t } = useTranslation("customImages");
  const readOnly = useImageReadOnly();
  if (!readOnly) return null;
  return (
    <Alert className={className}>
      <EyeIcon />
      <AlertTitle>{t("readOnly.title")}</AlertTitle>
      <AlertDescription>{t("readOnly.description")}</AlertDescription>
    </Alert>
  );
}
