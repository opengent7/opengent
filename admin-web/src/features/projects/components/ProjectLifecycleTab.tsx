import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { useCan } from "~/features/access/useCan";
import { configKeys, effectivePolicyQuery } from "~/features/config/api";
import { LifecycleForm } from "~/features/config/components/LifecycleForm";
import { PROJECT_ADMIN_FIELDS, type LifecycleSettings } from "~/features/config/lifecycle";
import { useApiMutation } from "~/hooks/useApiMutation";

type ProjectLifecycleTabProps = {
  tenant: string;
  project: components["schemas"]["Project"];
};

/**
 * 项目层生命周期策略（需求文档 §5.3.6、D-029）：租户管理员可以设置全部字段；项目管理员只能设置存活时间、保持唤醒上限与
 * 成员是否可调整，数值不超过租户的生效值（后端校验）。
 */
export function ProjectLifecycleTab({ tenant, project }: ProjectLifecycleTabProps) {
  const { t } = useTranslation(["config", "common"]);
  const admin = useCan("config.view");
  const key = [...configKeys.lifecycle(tenant), "project", project.id];
  const saved = useQuery({
    queryKey: key,
    queryFn: () => api.lifecyclePolicies.get({ path: { level: "project", scope_id: project.id } }),
  });
  const effective = useQuery(effectivePolicyQuery(tenant, { project_id: project.id }));
  const [draft, setDraft] = useState<{ settings: LifecycleSettings; valid: boolean } | null>(null);
  const save = useApiMutation({
    mutationFn: (s: LifecycleSettings) =>
      api.lifecyclePolicies.set({ path: { level: "project", scope_id: project.id }, body: s }),
    invalidate: [configKeys.lifecycle(tenant)],
    success: t("config:lifecycle.saved"),
    onSuccess: () => setDraft(null),
  });
  // 上一层的值：生效值中来源不是项目层的部分。
  const inherited = effective.data
    ? Object.fromEntries(
        Object.entries(effective.data.values).filter(
          ([k]) => effective.data.sources[k] !== "project",
        ),
      )
    : undefined;
  return (
    <Card className="max-w-3xl">
      <CardHeader>
        <CardTitle>{t("config:lifecycle.projectTitle")}</CardTitle>
        <CardDescription>
          {admin
            ? t("config:lifecycle.projectDescription")
            : t("config:lifecycle.projectAdminDescription")}
        </CardDescription>
      </CardHeader>
      <CardContent>
        {saved.isPending ? (
          <Skeleton className="h-40" />
        ) : saved.isError ? (
          <ErrorAlert error={saved.error} />
        ) : (
          <LifecycleForm
            key={saved.data.updated_at ?? "none"}
            idPrefix="lc-project"
            fields={admin ? undefined : PROJECT_ADMIN_FIELDS}
            value={draft?.settings ?? saved.data.settings}
            inherited={inherited}
            onChange={(settings, valid) => setDraft({ settings, valid })}
          />
        )}
      </CardContent>
      <CardFooter className="justify-end pt-4">
        <Button
          disabled={!draft || !draft.valid || save.isPending}
          onClick={() => draft && save.mutate(draft.settings)}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
