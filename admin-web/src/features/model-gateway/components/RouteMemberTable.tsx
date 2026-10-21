import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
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
} from "~/features/model-gateway/api";
import { ProviderKindBadge } from "~/features/model-gateway/components/ProviderKindBadge";

type RouteMemberTableProps = {
  tenant: string;
  /** 顺序即优先级：第一个最先尝试。 */
  members: readonly (RouteMember | RouteMemberInput)[];
  /** 每一行末尾的操作（编辑草稿时的上移、下移、移除）；不传时只读。 */
  actions?: (index: number) => ReactNode;
};

/** 路由组成员（草稿或发布版本）：优先级、连接、后端模型与协议。 */
export function RouteMemberTable({ tenant, members, actions }: RouteMemberTableProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const providers = useQuery(allGatewayProvidersQuery(tenant));
  const provider = (id: string) => providers.data?.find((p) => p.id === id);
  return (
    <div className="overflow-hidden rounded-lg border">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead className="w-16">{t("modelGateway:members.fields.priority")}</TableHead>
            <TableHead>{t("modelGateway:members.fields.provider")}</TableHead>
            <TableHead>{t("modelGateway:members.fields.backendModel")}</TableHead>
            <TableHead>{t("modelGateway:members.fields.protocol")}</TableHead>
            {actions ? (
              <TableHead className="w-40 text-right">
                <span className="sr-only">{t("common:table.actions")}</span>
              </TableHead>
            ) : null}
          </TableRow>
        </TableHeader>
        <TableBody>
          {members.map((m, i) => {
            const p = provider(m.provider_id);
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
                  <Badge variant="secondary">{t(`modelGateway:protocols.${m.protocol}`)}</Badge>
                </TableCell>
                {actions ? <TableCell className="text-right">{actions(i)}</TableCell> : null}
              </TableRow>
            );
          })}
        </TableBody>
      </Table>
    </div>
  );
}
