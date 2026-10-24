import { useTranslation } from "react-i18next";

import type { PluginKey } from "~/features/model-gateway/api";

/**
 * 已知情况的文案：哪些情况存在只以插件目录的兼容性记录为准（`compatibility.known_issues`，服务端
 * `catalog/compatibility/<plugin_key>.json`），界面按代码本地化——先找插件专属的说明
 * `pluginCatalog.knownIssuesByPlugin.<plugin>.<code>`，再找通用的 `pluginCatalog.knownIssues.<code>`，都没有时显示记录中的英文摘要。
 */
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
