import { TriangleAlertIcon } from "~/components/icons";
import { memo, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { useMeasuredVirtualWindow } from "~/hooks/useMeasuredVirtualWindow";

const AFFECTED_POLICIES_VIRTUAL_THRESHOLD = 40;
const AFFECTED_POLICIES_ROW_HEIGHT = 26;
const AFFECTED_POLICIES_VIEWPORT_HEIGHT = 144;
const AFFECTED_POLICIES_OVERSCAN = 6;

export type AffectedPolicyItem = {
  id: string;
  name: string;
  will_disable?: boolean;
};

type AffectedPoliciesAlertProps = {
  items: readonly AffectedPolicyItem[];
  title?: string;
  testId?: string;
  listMaxHeightClass?: string;
  footer?: ReactNode;
};

export const AffectedPoliciesAlert = memo(function AffectedPoliciesAlert({
  items,
  title,
  testId = "affected-policies",
  listMaxHeightClass = "max-h-36",
  footer,
}: AffectedPoliciesAlertProps) {
  const { t } = useTranslation(["modelGateway"]);
  const { scrollerRef, measureRow, isVirtualized, virtualWindow } =
    useMeasuredVirtualWindow<HTMLUListElement>({
      totalCount: items.length,
      estimatedRowHeight: AFFECTED_POLICIES_ROW_HEIGHT,
      defaultViewportHeight: AFFECTED_POLICIES_VIEWPORT_HEIGHT,
      threshold: AFFECTED_POLICIES_VIRTUAL_THRESHOLD,
      overscan: AFFECTED_POLICIES_OVERSCAN,
      resetKey: items,
      hasHeader: false,
    });

  if (items.length === 0 && !footer) return null;

  const startOffset = virtualWindow?.startIndex ?? 0;
  const visibleItems = virtualWindow
    ? items.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : items;

  return (
    <Alert data-testid={testId}>
      <TriangleAlertIcon />
      <AlertTitle>
        {title ?? t("modelGateway:cascadePreview.policiesTitle", { count: items.length })}
      </AlertTitle>
      <AlertDescription>
        {items.length > 0 ? (
          <ul
            ref={scrollerRef}
            className={
              isVirtualized
                ? `mt-1.5 flex ${listMaxHeightClass} flex-col overflow-y-auto`
                : `mt-1.5 flex ${listMaxHeightClass} flex-col gap-1 overflow-y-auto`
            }
          >
            {virtualWindow && virtualWindow.topSpacer > 0 ? (
              <li
                aria-hidden="true"
                data-slot="list-spacer"
                className="shrink-0"
                style={{ height: virtualWindow.topSpacer }}
              />
            ) : null}
            {visibleItems.map((p, i) => (
              <li
                key={p.id}
                ref={isVirtualized ? measureRow : undefined}
                data-virtual-index={isVirtualized ? startOffset + i : undefined}
                className={isVirtualized ? "pb-1" : undefined}
              >
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                  <span className="truncate font-medium text-foreground">{p.name}</span>
                  <Badge
                    variant={p.will_disable ? "destructive" : "secondary"}
                    className="shrink-0 text-xs"
                  >
                    {p.will_disable
                      ? t("modelGateway:cascadePreview.policyWillDisable")
                      : t("modelGateway:cascadePreview.policyWillClean")}
                  </Badge>
                </div>
              </li>
            ))}
            {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
              <li
                aria-hidden="true"
                data-slot="list-spacer"
                className="shrink-0"
                style={{ height: virtualWindow.bottomSpacer }}
              />
            ) : null}
          </ul>
        ) : null}
        {footer}
      </AlertDescription>
    </Alert>
  );
});
