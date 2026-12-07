import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import type { GatewayProvider } from "~/features/model-gateway/api";

type ProviderKindBadgeProps = { kind: GatewayProvider["provider_kind"] };

export function ProviderKindBadge({ kind }: ProviderKindBadgeProps) {
  const { t } = useTranslation("modelGateway");
  return <Badge variant={kind === "native" ? "secondary" : "outline"}>{t(`kinds.${kind}`)}</Badge>;
}
