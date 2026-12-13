import { TriangleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import type { AffectedRouteGroup } from "~/features/model-gateway/affectedRouteGroups";

type AffectedRouteGroupsAlertProps = {
  items: readonly AffectedRouteGroup[];
};

export function AffectedRouteGroupsAlert({ items }: AffectedRouteGroupsAlertProps) {
  const { t } = useTranslation(["modelGateway"]);
  if (items.length === 0) return null;
  return (
    <Alert data-testid="affected-route-groups">
      <TriangleAlertIcon />
      <AlertTitle>{t("modelGateway:routeDetach.title", { count: items.length })}</AlertTitle>
      <AlertDescription>
        <p>{t("modelGateway:routeDetach.description")}</p>
        <ul className="mt-1.5 flex max-h-36 flex-col gap-1 overflow-y-auto">
          {items.map((g) => (
            <li key={g.id} className="flex flex-wrap items-center justify-between gap-2 text-xs">
              <span className="truncate">
                <span className="font-medium text-foreground">{g.name}</span>{" "}
                <span className="font-mono text-muted-foreground">({g.modelSlug})</span>
              </span>
              <span className="flex shrink-0 flex-wrap items-center gap-1">
                {g.decisionModelCleared ? (
                  <Badge variant="outline" className="shrink-0 text-[11px]">
                    {t("modelGateway:routeDetach.decisionModelCleared")}
                  </Badge>
                ) : null}
                <Badge
                  variant={g.impact === "disable" ? "destructive" : "secondary"}
                  className="shrink-0 text-[11px]"
                >
                  {t(`modelGateway:routeDetach.impacts.${g.impact}`)}
                </Badge>
              </span>
            </li>
          ))}
        </ul>
      </AlertDescription>
    </Alert>
  );
}
