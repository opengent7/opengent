import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useId, useState } from "react";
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
import { Field, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { useCan } from "~/features/access/useCan";
import { configKeys, projectQuotaQuery } from "~/features/config/api";
import { QuotaUsageCell } from "~/features/config/components/QuotaUsageCell";
import {
  PROJECT_QUOTA_KEYS,
  type QuotaKey,
  type QuotaLimits,
  usageOf,
} from "~/features/config/quota";
import { useApiMutation } from "~/hooks/useApiMutation";

type ProjectQuotaTabProps = {
  tenant: string;
  project: components["schemas"]["Project"];
  onDirtyChange?: (dirty: boolean) => void;
};

type QuotaDraft = Record<QuotaKey, string>;

function initialDraft(limits: QuotaLimits): QuotaDraft {
  const draft = {} as QuotaDraft;
  for (const key of PROJECT_QUOTA_KEYS) {
    draft[key] = limits[key] !== undefined ? String(limits[key]) : "";
  }
  return draft;
}

function parseQuotaValue(
  raw: string,
): { valid: true; value: number | undefined } | { valid: false } {
  const s = raw.trim();
  if (s === "") return { valid: true, value: undefined };
  if (!/^\d+$/.test(s)) return { valid: false };
  const n = Number(s);
  if (!Number.isSafeInteger(n) || n < 0) return { valid: false };
  return { valid: true, value: n };
}

export function ProjectQuotaTab({ tenant, project, onDirtyChange }: ProjectQuotaTabProps) {
  const { t } = useTranslation(["config", "projects", "common"]);
  const canEdit = useCan("config.view");
  const query = useQuery(projectQuotaQuery(tenant, project.id));

  return (
    <Card data-testid="project-quota">
      <CardHeader>
        <CardTitle>{t("config:quotas.projectsTitle")}</CardTitle>
        {canEdit ? <CardDescription>{t("projects:quota.editHelp")}</CardDescription> : null}
      </CardHeader>
      {query.isPending ? (
        <CardContent>
          <Skeleton className="h-32" />
        </CardContent>
      ) : query.isError ? (
        <CardContent>
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        </CardContent>
      ) : canEdit ? (
        <ProjectQuotaForm
          key={JSON.stringify(query.data.limits)}
          tenant={tenant}
          projectId={project.id}
          usage={query.data.usage}
          limits={query.data.limits}
          onDirtyChange={onDirtyChange}
        />
      ) : (
        <CardContent>
          <dl className="grid grid-cols-[8rem_1fr] items-center gap-x-4 gap-y-3 text-xs">
            {PROJECT_QUOTA_KEYS.map((k) => (
              <div key={k} className="contents">
                <dt className="text-muted-foreground">{t(`config:quotas.keys.${k}`)}</dt>
                <dd>
                  <QuotaUsageCell
                    usage={usageOf(query.data.usage, k)}
                    limit={query.data.limits[k]}
                  />
                </dd>
              </div>
            ))}
          </dl>
        </CardContent>
      )}
    </Card>
  );
}

function ProjectQuotaForm({
  tenant,
  projectId,
  usage,
  limits,
  onDirtyChange,
}: {
  tenant: string;
  projectId: string;
  usage: components["schemas"]["QuotaUsage"];
  limits: QuotaLimits;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const { t } = useTranslation(["config", "projects", "common"]);
  const id = useId();
  const [draft, setDraft] = useState<QuotaDraft>(() => initialDraft(limits));

  const parsedEntries = PROJECT_QUOTA_KEYS.map((key) => {
    const parsed = parseQuotaValue(draft[key]);
    const saved = limits[key];
    const changed = parsed.valid ? parsed.value !== saved : true;
    return { key, parsed, changed };
  });

  const allValid = parsedEntries.every((entry) => entry.parsed.valid);
  const dirty = parsedEntries.some((entry) => entry.changed);

  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);

  const save = useApiMutation({
    mutationFn: (body: QuotaLimits) =>
      api.quotas.setProject({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project: projectId },
        body,
      }),
    invalidate: [configKeys.projectQuota(tenant, projectId)],
    success: t("config:quotas.saved"),
    toastError: false,
  });

  return (
    <form
      noValidate
      onSubmit={(e) => {
        e.preventDefault();
        if (!dirty || !allValid || save.isPending) return;
        const body: QuotaLimits = {};
        for (const entry of parsedEntries) {
          if (entry.parsed.valid && entry.parsed.value !== undefined) {
            body[entry.key] = entry.parsed.value;
          }
        }
        save.mutate(body);
      }}
    >
      <CardContent className="flex flex-col gap-5">
        {save.error ? <ErrorAlert error={save.error} /> : null}
        <dl className="grid grid-cols-[8rem_1fr] items-center gap-x-4 gap-y-3 text-xs">
          {PROJECT_QUOTA_KEYS.map((k) => (
            <div key={k} className="contents">
              <dt className="text-muted-foreground">{t(`config:quotas.keys.${k}`)}</dt>
              <dd>
                <QuotaUsageCell usage={usageOf(usage, k)} limit={limits[k]} />
              </dd>
            </div>
          ))}
        </dl>

        <div className="grid gap-4 border-t pt-4 sm:grid-cols-3">
          {parsedEntries.map(({ key, parsed }) => {
            const invalid = !parsed.valid;
            return (
              <Field key={key} data-invalid={invalid || undefined}>
                <FieldLabel htmlFor={`${id}-${key}`}>{t(`config:quotas.keys.${key}`)}</FieldLabel>
                <Input
                  id={`${id}-${key}`}
                  type="number"
                  min={0}
                  step={1}
                  className="tabular-nums"
                  aria-invalid={invalid || undefined}
                  disabled={save.isPending}
                  placeholder={t("config:quotas.unlimited")}
                  value={draft[key]}
                  onChange={(e) => setDraft((prev) => ({ ...prev, [key]: e.target.value }))}
                />
                {invalid ? <FieldError>{t("config:quotas.invalid")}</FieldError> : null}
              </Field>
            );
          })}
        </div>
      </CardContent>
      <CardFooter className="justify-end">
        <Button type="submit" disabled={!dirty || !allValid || save.isPending}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </form>
  );
}
