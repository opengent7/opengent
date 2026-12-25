import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import {
  allGatewayProvidersQuery,
  type RouteMember,
  type RouteMemberInput,
  type RouteStrategy,
} from "~/features/model-gateway/api";
import { ProviderKindBadge } from "~/features/model-gateway/components/ProviderKindBadge";

type RouteMemberTableProps = {
  tenant: string;
  members: readonly (RouteMember | RouteMemberInput)[];
  strategy?: RouteStrategy;
};

export function RouteMemberTable({ tenant, members, strategy }: RouteMemberTableProps) {
  const { t } = useTranslation("modelGateway");
  const providers = useQuery(allGatewayProvidersQuery(tenant));
  const providersById = new Map(providers.data?.map((p) => [p.id, p]));
  const weighted = strategy === "weighted";
  return (
    <div className="overflow-hidden rounded-lg border">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead className="w-16">{t("members.fields.priority")}</TableHead>
            <TableHead>{t("members.fields.provider")}</TableHead>
            <TableHead>{t("members.fields.backendModel")}</TableHead>
            <TableHead>{t("members.fields.protocol")}</TableHead>
            {weighted ? <TableHead className="w-28">{t("members.fields.weight")}</TableHead> : null}
          </TableRow>
        </TableHeader>
        <TableBody>
          {members.map((m, i) => {
            const p = providersById.get(m.provider_id);
            return (
              <TableRow
                // oxlint-disable-next-line react/no-array-index-key -- 成员没有 ID；同一成员可以出现在不同位置，位置就是身份。
                key={`${i}-${m.provider_id}-${m.backend_model}-${m.protocol}`}
              >
                <TableCell className="tabular-nums">{i + 1}</TableCell>
                <TableCell>
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-medium">{p?.name ?? m.provider_id}</span>
                    {p ? <ProviderKindBadge kind={p.provider_kind} /> : null}
                  </div>
                </TableCell>
                <TableCell>
                  <div className="flex flex-col font-mono">
                    <span>{m.backend_model}</span>
                    {m.backend_route_ref ? (
                      <span className="text-muted-foreground">{m.backend_route_ref}</span>
                    ) : null}
                  </div>
                </TableCell>
                <TableCell>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Badge variant="secondary">{t(`protocols.${m.protocol}`)}</Badge>
                    {m.enabled === false ? (
                      <Badge variant="outline" className="text-xs text-muted-foreground">
                        {t("routeEditor.memberDisabledTag")}
                      </Badge>
                    ) : null}
                    {m.reasoning_effort ? (
                      <Badge variant="outline" className="text-xs">
                        {t(`effort.${m.reasoning_effort}` as never)}
                      </Badge>
                    ) : null}
                  </div>
                </TableCell>
                {weighted ? <TableCell className="tabular-nums">{m.weight ?? 1}</TableCell> : null}
              </TableRow>
            );
          })}
        </TableBody>
      </Table>
    </div>
  );
}
