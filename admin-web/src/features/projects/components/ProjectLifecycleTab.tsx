import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { InfoIcon } from "~/components/icons";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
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
  onDirtyChange?: (dirty: boolean) => void;
};

function sameSettings(a: LifecycleSettings, b: LifecycleSettings): boolean {
  const keys = new Set([...Object.keys(a), ...Object.keys(b)]) as Set<keyof LifecycleSettings>;
  for (const k of keys) {
    if (JSON.stringify(a[k]) !== JSON.stringify(b[k])) return false;
  }
  return true;
}

export function ProjectLifecycleTab({ tenant, project, onDirtyChange }: ProjectLifecycleTabProps) {
  const { t } = useTranslation(["config", "common"]);
  const admin = useCan("config.view");
  const lifecyclePrefix = configKeys.lifecycle(tenant);
  const key = [...lifecyclePrefix, "project", project.id];
  const saved = useQuery({
    queryKey: key,
    queryFn: ({ signal }) =>
      api.lifecyclePolicies.get({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { level: "project", scope_id: project.id },
        signal,
      }),
  });
  const effective = useQuery(effectivePolicyQuery(tenant, { project_id: project.id }));
  const [draft, setDraft] = useState<{ settings: LifecycleSettings; valid: boolean } | null>(null);
  const dirty = draft !== null && !sameSettings(draft.settings, saved.data?.settings ?? {});
  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);
  const save = useApiMutation({
    mutationFn: (s: LifecycleSettings) =>
      api.lifecyclePolicies.set({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { level: "project", scope_id: project.id },
        body: s,
      }),
    invalidateFilters: () => [
      {
        queryKey: lifecyclePrefix,
        predicate: (query) => {
          const kind = query.queryKey[lifecyclePrefix.length];
          if (kind === "list") return true;
          if (kind === "project") return query.queryKey[lifecyclePrefix.length + 1] === project.id;
          if (kind === "effective") {
            const scope = query.queryKey[lifecyclePrefix.length + 1];
            if (!scope || typeof scope !== "object") return false;
            const s = scope as Record<string, unknown>;
            if (typeof s.project_id === "string" && s.project_id.length > 0) {
              return s.project_id === project.id;
            }
            return typeof s.instance_id === "string" && s.instance_id.length > 0;
          }
          return false;
        },
      },
    ],
    success: t("config:lifecycle.saved"),
    onSuccess: () => setDraft(null),
  });
  const inherited = effective.data
    ? Object.fromEntries(
        Object.entries(effective.data.values).filter(
          ([k]) => effective.data.sources[k] !== "project",
        ),
      )
    : undefined;
  const lockedByTenantAdmin = !admin && Boolean(saved.data?.id) && !saved.data?.bounded;
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("config:lifecycle.projectTitle")}</CardTitle>
        <CardDescription>
          {t(
            admin
              ? "config:lifecycle.projectDescription"
              : "config:lifecycle.projectAdminDescription",
          )}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {lockedByTenantAdmin ? (
          <Alert>
            <InfoIcon />
            <AlertDescription>{t("config:lifecycle.lockedByTenantAdmin")}</AlertDescription>
          </Alert>
        ) : null}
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
            boundedByInherited={!admin}
            disabled={lockedByTenantAdmin}
            onChange={(settings, valid) => setDraft({ settings, valid })}
          />
        )}
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={lockedByTenantAdmin || !dirty || !draft?.valid || save.isPending}
          onClick={() => draft && save.mutate(draft.settings)}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
