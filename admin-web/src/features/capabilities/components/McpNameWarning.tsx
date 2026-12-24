import { useTranslation } from "react-i18next";

import { CAPABILITY_NAME_RE } from "~/features/capabilities/limits";

export function McpNameWarning({ name }: { name: string }) {
  const { t } = useTranslation("agents");
  const value = name.trim();
  if (!CAPABILITY_NAME_RE.test(value)) return null;
  if (/^[a-z][a-z0-9-]{0,47}$/.test(value) && value !== "t3-code" && value !== "t3-code-direct")
    return null;
  return (
    <p role="status" className="text-xs text-warning-foreground">
      {t("t3Policy.preview.mcp.name_unsupported")}
    </p>
  );
}
