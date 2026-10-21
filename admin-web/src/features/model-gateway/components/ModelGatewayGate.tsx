import { LockIcon } from "lucide-react";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { useCan } from "~/features/access/useCan";

type ModelGatewayGateProps = { children: ReactNode };

/**
 * 模型网关只对租户管理员（含租户视图中的超级管理员）开放。路由守卫已经拦截其他角色，这里再兜底：不渲染子页面，
 * 也就不会发出任何请求。真正的鉴权在后端（AGENTS.md §4.5）。
 */
export function ModelGatewayGate({ children }: ModelGatewayGateProps) {
  const { t } = useTranslation("modelGateway");
  const allowed = useCan("model_gateway.manage");
  if (allowed) return children;
  return (
    <Empty>
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <LockIcon />
        </EmptyMedia>
        <EmptyTitle>{t("gate.title")}</EmptyTitle>
        <EmptyDescription>{t("gate.description")}</EmptyDescription>
      </EmptyHeader>
    </Empty>
  );
}
