import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Input } from "~/components/ui/input";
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
  MAX_ROUTE_WEIGHT,
  type RouteMember,
  type RouteMemberInput,
  type RouteStrategy,
  validWeight,
} from "~/features/model-gateway/api";
import { ProviderKindBadge } from "~/features/model-gateway/components/ProviderKindBadge";

type RouteMemberTableProps = {
  tenant: string;
  /** 顺序即优先级：第一个最先尝试。 */
  members: readonly (RouteMember | RouteMemberInput)[];
  /** 每一行末尾的操作（编辑草稿时的上移、下移、移除）；不传时只读。 */
  actions?: (index: number) => ReactNode;
  /** 策略为 weighted 时显示权重列。 */
  strategy?: RouteStrategy;
  /** 编辑草稿时修改权重；不传时权重只读。 */
  onWeightChange?: (index: number, weight: number) => void;
};

/** 路由组成员（草稿或发布版本）：优先级、连接、后端模型、协议，weighted 策略下还有权重。 */
export function RouteMemberTable({
  tenant,
  members,
  actions,
  strategy,
  onWeightChange,
}: RouteMemberTableProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const providers = useQuery(allGatewayProvidersQuery(tenant));
  const provider = (id: string) => providers.data?.find((p) => p.id === id);
  const weighted = strategy === "weighted";
  return (
    <div className="overflow-hidden rounded-lg border">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead className="w-16">{t("modelGateway:members.fields.priority")}</TableHead>
            <TableHead>{t("modelGateway:members.fields.provider")}</TableHead>
            <TableHead>{t("modelGateway:members.fields.backendModel")}</TableHead>
            <TableHead>{t("modelGateway:members.fields.protocol")}</TableHead>
            {weighted ? (
              <TableHead className="w-28">{t("modelGateway:members.fields.weight")}</TableHead>
            ) : null}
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
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Badge variant="secondary">{t(`modelGateway:protocols.${m.protocol}`)}</Badge>
                    {m.enabled === false ? (
                      <Badge variant="outline" className="text-[11px] text-muted-foreground">
                        {t("modelGateway:routeEditor.memberDisabledTag")}
                      </Badge>
                    ) : null}
                    {m.reasoning_effort ? (
                      <Badge variant="outline" className="text-[11px]">
                        {t(`modelGateway:effort.${m.reasoning_effort}` as never)}
                      </Badge>
                    ) : null}
                  </div>
                </TableCell>
                {weighted ? (
                  <TableCell className="tabular-nums">
                    {onWeightChange ? (
                      <WeightInput
                        label={t("modelGateway:members.weightLabel", { n: i + 1 })}
                        value={m.weight ?? 1}
                        onChange={(w) => onWeightChange(i, w)}
                      />
                    ) : (
                      (m.weight ?? 1)
                    )}
                  </TableCell>
                ) : null}
                {actions ? <TableCell className="text-right">{actions(i)}</TableCell> : null}
              </TableRow>
            );
          })}
        </TableBody>
      </Table>
    </div>
  );
}

type WeightInputProps = { label: string; value: number; onChange: (weight: number) => void };

/** 权重输入：1–100 的整数；清空或超出范围时标记为无效（草稿不能保存）。 */
function WeightInput({ label, value, onChange }: WeightInputProps) {
  return (
    <Input
      type="number"
      inputMode="numeric"
      min={1}
      max={MAX_ROUTE_WEIGHT}
      step={1}
      className="h-8 w-20 tabular-nums"
      aria-label={label}
      aria-invalid={!validWeight(value)}
      value={Number.isNaN(value) ? "" : String(value)}
      onChange={(e) => onChange(e.target.value === "" ? Number.NaN : Number(e.target.value))}
    />
  );
}
