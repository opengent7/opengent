import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import type { GatewayPolicy } from "~/features/model-gateway/api";
import { cn } from "~/lib/utils";

type InjectSystemPromptAction = NonNullable<GatewayPolicy["actions"]["inject_system_prompt"]>;

type PolicyActionBadgesProps = {
  deny?: boolean;
  capMaxTokens?: number;
  reasoningEffort?: string;
  preferProviderCount?: number;
  requirePiiRedaction?: boolean;
  injectSystemPrompt?: InjectSystemPromptAction;
  effortLabel?: string;
  piiLabel?: string;
  className?: string;
  badgeClassName?: string;
};

export function PolicyActionBadges({
  deny,
  capMaxTokens,
  reasoningEffort,
  preferProviderCount,
  requirePiiRedaction,
  injectSystemPrompt,
  effortLabel,
  piiLabel,
  className,
  badgeClassName,
}: PolicyActionBadgesProps) {
  const { t } = useTranslation("modelGateway");
  const hasAny =
    Boolean(deny) ||
    capMaxTokens !== undefined ||
    Boolean(reasoningEffort) ||
    Boolean(preferProviderCount && preferProviderCount > 0) ||
    Boolean(requirePiiRedaction) ||
    Boolean(injectSystemPrompt);
  if (!hasAny) return null;

  return (
    <div className={cn("flex flex-wrap gap-1.5", className)}>
      {deny ? (
        <Badge variant="destructive" className={badgeClassName}>
          {t("policies.summary.deny")}
        </Badge>
      ) : null}
      {reasoningEffort ? (
        <Badge variant="secondary" className={badgeClassName}>
          {effortLabel ??
            t("policies.summary.effort", {
              effort: t(`policies.efforts.${reasoningEffort}` as never),
            })}
        </Badge>
      ) : null}
      {capMaxTokens !== undefined ? (
        <Badge variant="secondary" className={badgeClassName}>
          {t("policies.summary.capTokens", { tokens: capMaxTokens })}
        </Badge>
      ) : null}
      {preferProviderCount && preferProviderCount > 0 ? (
        <Badge variant="secondary" className={badgeClassName}>
          {t("policies.summary.preferProviders", { count: preferProviderCount })}
        </Badge>
      ) : null}
      {requirePiiRedaction ? (
        <Badge variant="secondary" className={badgeClassName}>
          {piiLabel ?? t("policies.summary.requirePii")}
        </Badge>
      ) : null}
      {injectSystemPrompt ? (
        <Badge variant="secondary" className={badgeClassName}>
          {t("policies.summary.injectSystemPrompt", {
            mode: t(`policies.summary.injectModes.${injectSystemPrompt.mode}`),
          })}
        </Badge>
      ) : null}
    </div>
  );
}
