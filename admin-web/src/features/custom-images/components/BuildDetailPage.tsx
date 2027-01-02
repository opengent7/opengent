import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { RocketIcon } from "~/components/icons";
import { type ComponentProps, type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";

import { BackLink } from "~/components/BackLink";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyPanelBoundary, type LazyPanelLoader } from "~/components/LazyPanelBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import {
  allRuntimesQuery,
  buildQuery,
  type CustomImageBuild,
  customImageKeys,
  customImageQuery,
  revisionsQuery,
} from "~/features/custom-images/api";
import { BuildLogViewer } from "~/features/custom-images/components/BuildLogViewer";
import type { BuildScanTab } from "~/features/custom-images/components/BuildScanTab";
import { CancelBuildButton } from "~/features/custom-images/components/CancelBuildButton";
import {
  PublishRevisionDialog,
  revisionPublishable,
} from "~/features/custom-images/components/PublishActions";
import { formatDuration } from "~/features/custom-images/format";
import {
  BUILD_TABS,
  type BuildSearch,
  type BuildTab,
  type FindingSearch,
} from "~/features/custom-images/search";
import { useCanManageImage } from "~/features/custom-images/useImageAccess";
import { useRowWindow } from "~/hooks/useRowWindow";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { i18n } from "~/i18n";
import { formatBytes } from "~/lib/format";

const loadBuildScanTab: LazyPanelLoader<ComponentProps<typeof BuildScanTab>> = () =>
  import("~/features/custom-images/components/BuildScanTab").then((m) => ({
    default: m.BuildScanTab,
  }));

type BuildDetailPageProps = {
  tenant: string;
  buildId: string;
  search: BuildSearch;
  onSearchChange: (next: BuildSearch) => void;
};

export function BuildDetailPage({ tenant, buildId, search, onSearchChange }: BuildDetailPageProps) {
  const { t } = useTranslation(["customImages", "nav"]);
  const query = useQuery(buildQuery(tenant, buildId));
  const image = useQuery({
    ...customImageQuery(tenant, query.data?.custom_image_id ?? ""),
    enabled: query.data !== undefined,
  });
  const back = (
    <BackLink
      to={
        query.data
          ? "/t/$tenantSlug/config/custom-images/$imageId"
          : "/t/$tenantSlug/config/custom-images"
      }
      params={
        query.data
          ? { tenantSlug: tenant, imageId: query.data.custom_image_id }
          : { tenantSlug: tenant }
      }
      search={query.data ? { tab: "builds" } : undefined}
    >
      {image.data?.name ?? t("nav:items.customImages")}
    </BackLink>
  );
  return (
    <div className="flex flex-col gap-6">
      {query.isPending ? (
        <div className="flex flex-col gap-3" aria-busy="true">
          {back}
          <Skeleton className="h-7 w-64" />
          <Skeleton className="h-40" />
        </div>
      ) : query.isError ? (
        <>
          {back}
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        </>
      ) : (
        <BuildView
          tenant={tenant}
          build={query.data}
          search={search}
          onSearchChange={onSearchChange}
          back={back}
        />
      )}
    </div>
  );
}

const SCAN_ERRORS: ReadonlySet<string> = new Set(["IMAGE_SCAN_BLOCKED", "IMAGE_SCAN_FAILED"]);

type BuildViewProps = Omit<BuildDetailPageProps, "buildId"> & {
  build: CustomImageBuild;
  back: ReactNode;
};

function BuildView({ tenant, build: b, search, onSearchChange, back }: BuildViewProps) {
  const { t } = useTranslation("customImages");
  const queryClient = useQueryClient();
  const { formatDateTime } = useTimeZoneFormats();
  const runtimes = useQuery(allRuntimesQuery(tenant));
  const image = useQuery(customImageQuery(tenant, b.custom_image_id));
  const [publishing, setPublishing] = useState(false);
  const canManage = useCanManageImage(
    image.data ?? { scope: b.project_id ? "project" : "tenant", project_id: b.project_id },
  );
  const revisions = useQuery({
    ...revisionsQuery(tenant, b.custom_image_id),
    enabled: canManage && b.status === "succeeded",
  });
  const matchedRevision = revisions.data?.items.find((r) => r.revision === b.revision);
  const canPublishBuild =
    canManage &&
    b.status === "succeeded" &&
    Boolean(image.data) &&
    Boolean(matchedRevision && revisionPublishable(matchedRevision)) &&
    (image.data?.published_revision !== b.revision || image.data?.status === "deprecated");
  const runtime = runtimes.data?.find((r) => r.id === b.runtime_version_id)?.version;
  const errorKey = `customImages:buildErrors.${b.error_code}`;
  const rows: { label: string; value: ReactNode }[] = [
    { label: t("fields.revision"), value: t("revisionN", { n: b.revision }) },
    {
      label: t("fields.runtime"),
      value: <span className="font-mono">{runtime ?? b.runtime_version_id}</span>,
    },
    { label: t("fields.platform"), value: <span className="font-mono">{b.platform}</span> },
    {
      label: t("fields.trigger"),
      value: b.source_build_id ? (
        <span>
          {t(`triggers.${b.trigger}`)}
          {" / "}
          <Link
            to="/t/$tenantSlug/config/custom-images/builds/$buildId"
            params={{ tenantSlug: tenant, buildId: b.source_build_id }}
            className="font-mono hover:underline"
          >
            {t("sourceBuild", { id: b.source_build_id })}
          </Link>
        </span>
      ) : (
        t(`triggers.${b.trigger}`)
      ),
    },
    {
      label: t("fields.scan"),
      value: <StatusBadge kind="imageScan" status={b.scan_status} />,
    },
    {
      label: t("fields.baseImage"),
      value: <span className="font-mono text-xs break-all">{b.base_image_ref}</span>,
    },
    {
      label: t("fields.imageRef"),
      value: b.image_ref ? (
        <span className="inline-flex items-center gap-1">
          <span className="font-mono text-xs break-all">{b.image_ref}</span>
          <CopyButton value={b.image_ref} label={t("fields.imageRef")} />
        </span>
      ) : (
        "—"
      ),
    },
    {
      label: t("fields.imageTag"),
      value: b.image_tag ? <span className="font-mono text-xs break-all">{b.image_tag}</span> : "—",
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
      <div className="flex flex-col gap-2">
        {back}
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="flex flex-col gap-1">
            <div className="flex flex-wrap items-center gap-3">
              <h1 className="text-xl font-medium tracking-tight">{t("buildTitle")}</h1>
              <StatusBadge kind="imageBuild" status={b.status} />
            </div>
            <div className="flex items-center gap-1.5">
              <p className="font-mono text-sm text-muted-foreground">{b.id}</p>
              <CopyButton value={b.id} label={t("buildTitle")} />
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {canPublishBuild ? (
              <Button size="sm" onClick={() => setPublishing(true)}>
                <RocketIcon data-icon="inline-start" />
                {t("publish.title", { n: b.revision })}
              </Button>
            ) : null}
            {canManage ? <CancelBuildButton tenant={tenant} build={b} size="default" /> : null}
          </div>
        </div>
      </div>
      {image.data ? (
        <PublishRevisionDialog
          tenant={tenant}
          image={image.data}
          revision={publishing ? b.revision : null}
          onClose={() => setPublishing(false)}
        />
      ) : null}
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
            {SCAN_ERRORS.has(b.error_code) && search.tab !== "scan" ? (
              <Button
                variant="link"
                size="sm"
                className="h-auto px-0"
                onClick={() => onSearchChange({ ...search, tab: "scan" })}
              >
                {t("scan.viewReport")}
              </Button>
            ) : null}
          </AlertDescription>
        </Alert>
      ) : null}
      <Tabs
        value={search.tab}
        onValueChange={(v) => onSearchChange({ ...search, tab: v as BuildTab })}
      >
        <TabsList variant="line">
          {BUILD_TABS.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`buildTabs.${x}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="overview" keepMounted className="pt-4">
          <div className="grid gap-6 xl:grid-cols-[minmax(0,24rem)_minmax(0,1fr)]">
            {search.tab === "overview" ? (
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
                <VerificationCard build={b} />
                <StrippedFilesCard files={b.stripped_files} />
              </div>
            ) : null}
            <div className="flex min-w-0 flex-col">
              <BuildLogViewer
                tenant={tenant}
                buildId={b.id}
                paused={search.tab !== "overview"}
                onEnded={() => {
                  void queryClient.invalidateQueries({
                    queryKey: customImageKeys.build(tenant, b.id),
                  });
                  void queryClient.invalidateQueries({
                    queryKey: customImageKeys.builds(tenant, b.custom_image_id),
                  });
                }}
              />
            </div>
          </div>
        </TabsContent>
        <TabsContent value="scan" className="pt-4">
          {search.tab === "scan" ? (
            <LazyPanelBoundary
              load={loadBuildScanTab}
              namespaces={["customImages", "common", "status"]}
              componentProps={{
                tenant,
                build: b,
                canManage,
                filters: findingFilters(search),
                onFiltersChange: (next) => onSearchChange({ ...next, tab: "scan" }),
              }}
              fallback={
                <div className="flex flex-col gap-3" aria-busy="true">
                  <Skeleton className="h-40" />
                  <Skeleton className="h-64" />
                </div>
              }
            />
          ) : null}
        </TabsContent>
      </Tabs>
    </>
  );
}

function findingFilters({ tab: _tab, ...rest }: BuildSearch): FindingSearch {
  return rest;
}

function VerificationCard({ build: b }: { build: CustomImageBuild }) {
  const { t } = useTranslation("customImages");
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("verification.title")}</CardTitle>
        <CardAction>
          <StatusBadge kind="imageVerification" status={b.verification_status} />
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 text-sm">
        <p className="text-muted-foreground">{t(`verification.help.${b.verification_status}`)}</p>
        {b.verification_id ? (
          <p className="text-xs">
            <span className="text-muted-foreground">{t("verification.record")}</span>{" "}
            <span className="font-mono">{b.verification_id}</span>
          </p>
        ) : null}
      </CardContent>
    </Card>
  );
}

const STRIPPED_ROW_HEIGHT = 24;
const STRIPPED_VIEWPORT_HEIGHT = 288;
const STRIPPED_VIRTUAL_THRESHOLD = 50;

function StrippedFilesCard({ files }: { files: string[] }) {
  const { t } = useTranslation("customImages");
  const {
    range,
    ref: scroller,
    enabled,
  } = useRowWindow<HTMLDivElement>(
    files.length,
    STRIPPED_ROW_HEIGHT,
    STRIPPED_VIEWPORT_HEIGHT,
    STRIPPED_VIRTUAL_THRESHOLD,
  );
  const visibleFiles = enabled ? files.slice(range.startIndex, range.endIndex) : files;
  let widestFile = "";
  if (enabled) {
    for (let i = 0; i < files.length; i++) {
      const f = files[i]!;
      if (f.length > widestFile.length) widestFile = f;
    }
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("strippedFiles")}</CardTitle>
      </CardHeader>
      <CardContent>
        {files.length > 0 ? (
          enabled ? (
            <div ref={scroller} className="max-h-72 overflow-auto">
              <div
                aria-hidden="true"
                data-slot="stripped-files-width-anchor"
                className="pointer-events-none invisible h-0 w-max overflow-hidden font-mono text-xs whitespace-nowrap select-none"
              >
                {widestFile}
              </div>
              {range.topSpacer > 0 ? (
                <div aria-hidden="true" style={{ height: range.topSpacer }} />
              ) : null}
              <ul
                className="flex min-w-max flex-col font-mono text-xs"
                aria-label={t("strippedFiles")}
              >
                {visibleFiles.map((f) => (
                  <li key={f} title={f} className="h-6 shrink-0 leading-6 whitespace-nowrap">
                    {f}
                  </li>
                ))}
              </ul>
              {range.bottomSpacer > 0 ? (
                <div aria-hidden="true" style={{ height: range.bottomSpacer }} />
              ) : null}
            </div>
          ) : (
            <ul className="flex flex-col gap-1 font-mono text-xs" aria-label={t("strippedFiles")}>
              {files.map((f) => (
                <li key={f} className="break-all">
                  {f}
                </li>
              ))}
            </ul>
          )
        ) : (
          <p className="text-sm text-muted-foreground">{t("strippedFilesNone")}</p>
        )}
      </CardContent>
    </Card>
  );
}
