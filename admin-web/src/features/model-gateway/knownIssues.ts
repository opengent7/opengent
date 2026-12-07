import { useTranslation } from "react-i18next";

import type { PluginKey } from "~/features/model-gateway/api";

export function useKnownIssueText(pluginKey: PluginKey) {
  const { t, i18n } = useTranslation("modelGateway");
  return (code: string, summary: string) => {
    for (const key of [
      `modelGateway:pluginCatalog.knownIssuesByPlugin.${pluginKey}.${code}`,
      `modelGateway:pluginCatalog.knownIssues.${code}`,
    ]) {
      if (i18n.exists(key)) return t(key as never);
    }
    return summary;
  };
}
