import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import type { GatewayProvider } from "~/features/model-gateway/api";

type ProviderKindBadgeProps = { kind: GatewayProvider["provider_kind"] };

/** 自有内核（一方插件）与外部连接用不同样式区分，文案同时说明，不只靠样式（AGENTS.md §4.3）。 */
export function ProviderKindBadge({ kind }: ProviderKindBadgeProps) {
  const { t } = useTranslation("modelGateway");
  return <Badge variant={kind === "native" ? "secondary" : "outline"}>{t(`kinds.${kind}`)}</Badge>;
}
