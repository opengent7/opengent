import { EyeIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { useImageReadOnly } from "~/features/custom-images/useImageAccess";

/** 超级管理员在租户视图中只读时（第 64 项）的说明；不受限制时不渲染。 */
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
