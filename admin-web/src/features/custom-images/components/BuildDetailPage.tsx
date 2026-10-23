import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronLeftIcon } from "lucide-react";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import {
  buildQuery,
  buildRuntimesQuery,
  type CustomImageBuild,
  customImageKeys,
  customImageQuery,
} from "~/features/custom-images/api";
import { BuildLogViewer } from "~/features/custom-images/components/BuildLogViewer";
import { CancelBuildButton } from "~/features/custom-images/components/CancelBuildButton";
import { formatDuration } from "~/features/custom-images/format";
import { useCanManageImage } from "~/features/custom-images/useImageAccess";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { i18n } from "~/i18n";
import { formatBytes } from "~/lib/format";

type BuildDetailPageProps = { tenant: string; buildId: string };

/** 构建详情（plan-custom-images.md 4.6、4.8）：状态、修订与 Runtime、产物与失败原因、实时日志；进行中可以取消。 */
export function BuildDetailPage({ tenant, buildId }: BuildDetailPageProps) {
  const { t } = useTranslation(["customImages", "nav"]);
  const query = useQuery(buildQuery(tenant, buildId));
  const image = useQuery({
    ...customImageQuery(tenant, query.data?.custom_image_id ?? ""),
    enabled: query.data !== undefined,
  });
  return (
    <div className="flex flex-col gap-6">
      <Button
        variant="link"
        className="w-fit px-0 text-muted-foreground"
        render={
          query.data ? (
            <Link
              to="/t/$tenantSlug/config/custom-images/$imageId"
              params={{ tenantSlug: tenant, imageId: query.data.custom_image_id }}
              search={{ tab: "builds" }}
            />
          ) : (
            <Link to="/t/$tenantSlug/config/custom-images" params={{ tenantSlug: tenant }} />
          )
        }
      >
        <ChevronLeftIcon data-icon="inline-start" />
        {image.data?.name ?? t("nav:items.customImages")}
      </Button>
      {query.isPending ? (
        <div className="flex flex-col gap-3" aria-busy="true">
          <Skeleton className="h-7 w-64" />
          <Skeleton className="h-40" />
        </div>
      ) : query.isError ? (
        <ErrorAlert error={query.error} />
      ) : (
        <BuildView tenant={tenant} build={query.data} />
      )}
    </div>
  );
}

function BuildView({ tenant, build: b }: { tenant: string; build: CustomImageBuild }) {
  const { t } = useTranslation("customImages");
  const queryClient = useQueryClient();
  const { formatDateTime } = useTimeZoneFormats();
  const runtimes = useQuery(buildRuntimesQuery(tenant));
  const image = useQuery(customImageQuery(tenant, b.custom_image_id));
  const canManage = useCanManageImage(
    image.data ?? { scope: b.project_id ? "project" : "tenant", project_id: b.project_id },
  );
  const runtime = runtimes.data?.find((r) => r.id === b.runtime_version_id)?.version;
  const errorKey = `customImages:buildErrors.${b.error_code}`;
  const rows: { label: string; value: ReactNode }[] = [
    { label: t("fields.revision"), value: t("revisionN", { n: b.revision }) },
    {
      label: t("fields.runtime"),
      value: <span className="font-mono">{runtime ?? b.runtime_version_id}</span>,
    },
    { label: t("fields.platform"), value: <span className="font-mono">{b.platform}</span> },
    { label: t("fields.trigger"), value: t(`triggers.${b.trigger}`) },
    {
      label: t("fields.baseImage"),
      value: <span className="font-mono text-xs break-all">{b.base_image_ref}</span>,
    },
    {
      label: t("fields.imageRef"),
      value: b.image_ref ? <span className="font-mono text-xs break-all">{b.image_ref}</span> : "—",
    },
    {
      label: t("fields.addedBytes"),
      value: (
        <span className="tabular-nums">{b.added_bytes > 0 ? formatBytes(b.added_bytes) : "—"}</span>
      ),
    },
    {
      label: t("fields.duration"),
      value: (
        <span className="tabular-nums">
          {b.build_seconds ? formatDuration(b.build_seconds) : "—"}
        </span>
      ),
    },
    {
      label: t("fields.startedAt"),
      value: b.started_at ? formatDateTime(b.started_at) : "—",
    },
    {
      label: t("fields.finishedAt"),
      value: b.finished_at ? formatDateTime(b.finished_at) : "—",
    },
  ];
  return (
    <>
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <div className="flex flex-wrap items-center gap-3">
            <h1 className="text-xl font-semibold tracking-tight">{t("buildTitle")}</h1>
            <StatusBadge kind="imageBuild" status={b.status} />
          </div>
          <p className="font-mono text-sm text-muted-foreground">{b.id}</p>
        </div>
        {canManage ? <CancelBuildButton tenant={tenant} build={b} size="default" /> : null}
      </div>
      {b.status === "built" ? (
        <Alert>
          <AlertTitle>{t("builtNotice.title")}</AlertTitle>
          <AlertDescription>{t("builtNotice.description")}</AlertDescription>
        </Alert>
      ) : null}
      {b.error_code || b.error ? (
        <Alert variant="destructive">
          <AlertTitle>
            {b.error_code && i18n.exists(errorKey)
              ? t(errorKey as never)
              : t("buildErrors.generic")}
          </AlertTitle>
          <AlertDescription>
            {b.error_code ? <p className="font-mono text-xs">{b.error_code}</p> : null}
            {b.error ? <p>{b.error}</p> : null}
          </AlertDescription>
        </Alert>
      ) : null}
      <div className="grid gap-6 xl:grid-cols-[minmax(0,24rem)_minmax(0,1fr)]">
        <div className="flex flex-col gap-6">
          <Card>
            <CardHeader>
              <CardTitle>{t("buildInfo")}</CardTitle>
            </CardHeader>
            <CardContent>
              <dl className="grid grid-cols-[auto_1fr] gap-x-6 gap-y-3 text-sm">
                {rows.map((r) => (
                  <div key={r.label} className="contents">
                    <dt className="text-muted-foreground">{r.label}</dt>
                    <dd className="min-w-0">{r.value}</dd>
                  </div>
                ))}
              </dl>
            </CardContent>
          </Card>
          {b.stripped_files.length > 0 ? (
            <Card>
              <CardHeader>
                <CardTitle>{t("strippedFiles")}</CardTitle>
              </CardHeader>
              <CardContent>
                <ul className="flex flex-col gap-1 font-mono text-xs">
                  {b.stripped_files.map((f) => (
                    <li key={f} className="break-all">
                      {f}
                    </li>
                  ))}
                </ul>
              </CardContent>
            </Card>
          ) : null}
        </div>
        <div className="min-w-0">
          <BuildLogViewer
            tenant={tenant}
            buildId={b.id}
            onEnded={() => {
              void queryClient.invalidateQueries({ queryKey: customImageKeys.build(tenant, b.id) });
              void queryClient.invalidateQueries({
                queryKey: customImageKeys.builds(tenant, b.custom_image_id),
              });
            }}
          />
        </div>
      </div>
    </>
  );
}
