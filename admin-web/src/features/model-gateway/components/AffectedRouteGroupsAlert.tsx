import { TriangleAlertIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import type { AffectedRouteGroup } from "~/features/model-gateway/affectedRouteGroups";
import { useMeasuredVirtualWindow } from "~/hooks/useMeasuredVirtualWindow";

const AFFECTED_VIRTUAL_THRESHOLD = 50;
const AFFECTED_ROW_HEIGHT = 24;
const AFFECTED_VIEWPORT_HEIGHT = 144;
const AFFECTED_OVERSCAN = 6;

type AffectedRouteGroupsAlertProps = {
  items: readonly AffectedRouteGroup[];
};

export function AffectedRouteGroupsAlert({ items }: AffectedRouteGroupsAlertProps) {
  const { t } = useTranslation(["modelGateway"]);
  const { scrollerRef, measureRow, isVirtualized, virtualWindow } =
    useMeasuredVirtualWindow<HTMLUListElement>({
      totalCount: items.length,
      estimatedRowHeight: AFFECTED_ROW_HEIGHT,
      defaultViewportHeight: AFFECTED_VIEWPORT_HEIGHT,
      threshold: AFFECTED_VIRTUAL_THRESHOLD,
      overscan: AFFECTED_OVERSCAN,
      resetKey: items,
      hasHeader: false,
    });
  if (items.length === 0) return null;
  const startOffset = virtualWindow?.startIndex ?? 0;
  const visibleItems = virtualWindow
    ? items.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : items;
  return (
    <Alert data-testid="affected-route-groups">
      <TriangleAlertIcon />
      <AlertTitle>{t("modelGateway:routeDetach.title", { count: items.length })}</AlertTitle>
      <AlertDescription>
        <p>{t("modelGateway:routeDetach.description")}</p>
        <ul ref={scrollerRef} className="mt-1.5 flex max-h-36 flex-col gap-1 overflow-y-auto">
          {virtualWindow && virtualWindow.topSpacer > 0 ? (
            <li
              aria-hidden="true"
              data-slot="list-spacer"
              className="shrink-0"
              style={{ height: virtualWindow.topSpacer }}
            />
          ) : null}
          {visibleItems.map((g, i) => (
            <li
              key={g.id}
              ref={isVirtualized ? measureRow : undefined}
              data-virtual-index={isVirtualized ? startOffset + i : undefined}
              className="flex flex-wrap items-center justify-between gap-2 text-xs"
            >
              <span className="truncate">
                <span className="font-medium text-foreground">{g.name}</span>{" "}
                <span className="font-mono text-muted-foreground">({g.modelSlug})</span>
              </span>
              <span className="flex shrink-0 flex-wrap items-center gap-1">
                {g.decisionModelCleared ? (
                  <Badge variant="outline" className="shrink-0 text-xs">
                    {t("modelGateway:routeDetach.decisionModelCleared")}
                  </Badge>
                ) : null}
                <Badge
                  variant={g.impact === "disable" ? "destructive" : "secondary"}
                  className="shrink-0 text-xs"
                >
                  {t(`modelGateway:routeDetach.impacts.${g.impact}`)}
                </Badge>
              </span>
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
      </AlertDescription>
    </Alert>
  );
}
