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
import { useMeasuredVirtualWindow } from "~/hooks/useMeasuredVirtualWindow";

const MEMBER_TABLE_VIRTUAL_THRESHOLD = 50;
const MEMBER_TABLE_ROW_HEIGHT = 52;
const MEMBER_TABLE_VIEWPORT_HEIGHT = 384;
const MEMBER_TABLE_OVERSCAN = 6;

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
  const colSpan = weighted ? 5 : 4;
  const { scrollerRef, measureRow, isVirtualized, virtualWindow } =
    useMeasuredVirtualWindow<HTMLDivElement>({
      totalCount: members.length,
      estimatedRowHeight: MEMBER_TABLE_ROW_HEIGHT,
      defaultViewportHeight: MEMBER_TABLE_VIEWPORT_HEIGHT,
      threshold: MEMBER_TABLE_VIRTUAL_THRESHOLD,
      overscan: MEMBER_TABLE_OVERSCAN,
      resetKey: members,
    });
  const startOffset = virtualWindow?.startIndex ?? 0;
  const renderedMembers = virtualWindow
    ? members.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : members;
  return (
    <div className="overflow-hidden rounded-lg border">
      <Table
        containerRef={scrollerRef}
        containerClassName={isVirtualized ? "max-h-96 overflow-y-auto" : undefined}
        aria-rowcount={isVirtualized ? members.length + 1 : undefined}
      >
        <TableHeader
          className={isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined}
        >
          <TableRow aria-rowindex={isVirtualized ? 1 : undefined}>
            <TableHead className="w-16">{t("members.fields.priority")}</TableHead>
            <TableHead>{t("members.fields.provider")}</TableHead>
            <TableHead>{t("members.fields.backendModel")}</TableHead>
            <TableHead>{t("members.fields.protocol")}</TableHead>
            {weighted ? <TableHead className="w-28">{t("members.fields.weight")}</TableHead> : null}
          </TableRow>
        </TableHeader>
        <TableBody>
          {virtualWindow && virtualWindow.topSpacer > 0 ? (
            <tr aria-hidden="true" data-slot="table-spacer">
              <td
                colSpan={colSpan}
                style={{ height: virtualWindow.topSpacer, padding: 0, border: 0 }}
              />
            </tr>
          ) : null}
          {renderedMembers.map((m, i) => {
            const idx = startOffset + i;
            const p = providersById.get(m.provider_id);
            return (
              <TableRow
                // oxlint-disable-next-line react/no-array-index-key -- 成员没有 ID；同一成员可以出现在不同位置，位置就是身份。
                key={`${idx}-${m.provider_id}-${m.backend_model}-${m.protocol}`}
                ref={isVirtualized ? measureRow : undefined}
                data-virtual-index={isVirtualized ? idx : undefined}
                aria-rowindex={isVirtualized ? idx + 2 : undefined}
              >
                <TableCell className="tabular-nums">{idx + 1}</TableCell>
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
          {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
            <tr aria-hidden="true" data-slot="table-spacer">
              <td
                colSpan={colSpan}
                style={{ height: virtualWindow.bottomSpacer, padding: 0, border: 0 }}
              />
            </tr>
          ) : null}
        </TableBody>
      </Table>
    </div>
  );
}
