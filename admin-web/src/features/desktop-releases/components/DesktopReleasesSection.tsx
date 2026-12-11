import { zodResolver } from "@hookform/resolvers/zod";
import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { MonitorDownIcon, PlusIcon } from "lucide-react";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { CopyButton } from "~/components/CopyButton";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import {
  desktopReleaseKeys,
  desktopReleasePolicyQuery,
  desktopReleasesQuery,
} from "~/features/desktop-releases/api";
import { CreateDesktopReleaseDialog } from "~/features/desktop-releases/components/CreateDesktopReleaseDialog";
import { desktopPolicySchema } from "~/features/desktop-releases/schema";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Release = components["schemas"]["DesktopRelease"];
type Policy = components["schemas"]["DesktopChannelPolicy"];
type PolicyUpdate = components["schemas"]["DesktopChannelPolicyUpdate"];

export function DesktopReleasesSection() {
  const { t } = useTranslation(["platform", "common"]);
  const { formatDate } = useTimeZoneFormats();
  const releases = useQuery(desktopReleasesQuery());
  const policies = useQuery(desktopReleasePolicyQuery());
  const [creating, setCreating] = useState(false);
  const columns: ColumnDef<Release>[] = [
    {
      id: "version",
      header: t("platform:desktop.version"),
      cell: ({ row }) => <span className="font-mono">{row.original.version}</span>,
    },
    {
      id: "channel",
      header: t("platform:desktop.channel"),
      cell: ({ row }) => (
        <Badge variant="outline">{t(`platform:desktop.channels.${row.original.channel}`)}</Badge>
      ),
    },
    {
      id: "platform",
      header: t("platform:desktop.platformArch"),
      cell: ({ row }) =>
        t("platform:desktop.platformArchValue", {
          platform: t(`platform:desktop.platforms.${row.original.platform}`),
          arch: row.original.arch,
        }),
    },
    {
      id: "staging",
      header: t("platform:desktop.staging"),
      meta: { className: "tabular-nums" },
      cell: ({ row }) =>
        t("platform:desktop.percentage", { value: row.original.staging_percentage }),
    },
    {
      id: "created",
      header: t("platform:desktop.created"),
      cell: ({ row }) => formatDate(row.original.created_at),
    },
  ];
  return (
    <section className="flex flex-col gap-4" aria-labelledby="desktop-releases-title">
      <Card>
        <CardHeader className="flex flex-row flex-wrap items-center justify-between gap-2">
          <CardTitle id="desktop-releases-title">{t("platform:desktop.title")}</CardTitle>
          <Button size="sm" onClick={() => setCreating(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("platform:desktop.register")}
          </Button>
        </CardHeader>
        <CardContent>
          <DataTable
            columns={columns}
            data={releases.data}
            isPending={releases.isPending}
            isRefreshing={releases.isFetching && !releases.isPending}
            error={releases.error}
            onRetry={() => void releases.refetch()}
            getRowId={(row) => row.id}
            empty={{
              icon: MonitorDownIcon,
              title: t("platform:desktop.empty"),
              description: t("platform:desktop.emptyDescription"),
            }}
          />
        </CardContent>
      </Card>
      {creating ? <CreateDesktopReleaseDialog onClose={() => setCreating(false)} /> : null}
      {policies.isPending ? (
        <Skeleton className="h-64" />
      ) : policies.isError ? (
        <ErrorAlert error={policies.error} onRetry={() => void policies.refetch()} />
      ) : (
        <div className="grid gap-4 lg:grid-cols-2">
          {policies.data.items.map((policy) => (
            <ChannelPolicyForm
              key={`${policy.channel}:${policy.recommended_version}:${policy.minimum_version}`}
              policy={policy}
            />
          ))}
        </div>
      )}
    </section>
  );
}

function ChannelPolicyForm({ policy }: { policy: Policy }) {
  const { t } = useTranslation(["platform", "common"]);
  const {
    register,
    handleSubmit,
    formState: { isDirty },
  } = useForm<PolicyUpdate>({
    resolver: zodResolver(desktopPolicySchema),
    defaultValues: {
      recommended_version: policy.recommended_version,
      minimum_version: policy.minimum_version,
    },
  });
  const save = useApiMutation({
    mutationFn: (body: PolicyUpdate) =>
      api.desktopReleases.updatePolicy({ path: { channel: policy.channel }, body }),
    invalidate: [desktopReleaseKeys.policy()],
    success: t("platform:desktop.saved"),
  });
  return (
    <form
      onSubmit={handleSubmit((values) => save.mutate(values))}
      aria-label={t("platform:desktop.policyTitle", {
        channel: t(`platform:desktop.channels.${policy.channel}`),
      })}
    >
      <Card>
        <CardHeader>
          <CardTitle>
            {t("platform:desktop.policyTitle", {
              channel: t(`platform:desktop.channels.${policy.channel}`),
            })}
          </CardTitle>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            {save.error ? <ErrorAlert error={save.error} /> : null}
            <Field>
              <FieldLabel htmlFor={`desktop-${policy.channel}-recommended`}>
                {t("platform:desktop.recommended")}
              </FieldLabel>
              <Input
                id={`desktop-${policy.channel}-recommended`}
                {...register("recommended_version")}
                disabled={save.isPending}
                className="font-mono"
              />
            </Field>
            <Field>
              <FieldLabel htmlFor={`desktop-${policy.channel}-minimum`}>
                {t("platform:desktop.minimum")}
              </FieldLabel>
              <Input
                id={`desktop-${policy.channel}-minimum`}
                {...register("minimum_version")}
                disabled={save.isPending}
                className="font-mono"
              />
            </Field>
            <Field>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor={`desktop-${policy.channel}-url`}>
                  {t("platform:desktop.updateUrl")}
                </FieldLabel>
                <HelpTip content={t("platform:desktop.updateUrlDescription")} />
              </div>
              <div className="flex items-center gap-2">
                <Input
                  id={`desktop-${policy.channel}-url`}
                  value={policy.update_url}
                  readOnly
                  className="font-mono"
                />
                <CopyButton value={policy.update_url} label={t("platform:desktop.updateUrl")} />
              </div>
            </Field>
          </FieldGroup>
        </CardContent>
        <CardFooter className="justify-end">
          <Button type="submit" disabled={!isDirty || save.isPending}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      </Card>
    </form>
  );
}
