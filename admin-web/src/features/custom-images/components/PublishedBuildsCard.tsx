import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import {
  buildRuntimesQuery,
  type CustomImage,
  type CustomImageBuild,
  recentBuildsQuery,
} from "~/features/custom-images/api";
import { revisionTargets } from "~/features/custom-images/publish";

type PublishedBuildsCardProps = { tenant: string; image: CustomImage };

/**
 * 已发布修订（没有时为最新修订）在各个已发布 Runtime 版本与架构上的构建：最近一次构建的状态，以及可供发布与实例使用的
 * 成功构建（plan-custom-images.md 第九节"各 Runtime 版本上的构建状态"）。数据来自最近的构建列表。
 */
export function PublishedBuildsCard({ tenant, image }: PublishedBuildsCardProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const builds = useQuery(recentBuildsQuery(tenant, image.id));
  const runtimes = useQuery(buildRuntimesQuery(tenant));
  const revision = image.published_revision ?? image.latest_revision;
  const error = builds.error ?? runtimes.error;
  const rows =
    builds.data && runtimes.data ? revisionTargets(builds.data, revision, runtimes.data) : [];
  return (
    <Card>
      <CardHeader>
        <CardTitle>
          {image.published_revision
            ? t("customImages:targets.titlePublished", { n: revision })
            : t("customImages:targets.titleLatest", { n: revision })}
        </CardTitle>
        <CardDescription>
          {image.published_revision
            ? t("customImages:targets.help")
            : t("customImages:targets.helpUnpublished")}
        </CardDescription>
      </CardHeader>
      <CardContent>
        {builds.isPending || runtimes.isPending ? (
          <Skeleton className="h-20" aria-busy="true" />
        ) : error ? (
          <ErrorAlert error={error} />
        ) : rows.length === 0 ? (
          <p className="text-sm text-muted-foreground">{t("customImages:targets.noRuntimes")}</p>
        ) : (
          <div className="overflow-hidden rounded-lg border">
            <Table aria-label={t("customImages:targets.table")}>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("customImages:fields.runtime")}</TableHead>
                  <TableHead>{t("customImages:fields.platform")}</TableHead>
                  <TableHead>{t("customImages:targets.latest")}</TableHead>
                  <TableHead>{t("customImages:targets.usable")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((r) => (
                  <TableRow key={`${r.runtimeVersionId}:${r.platform ?? ""}`}>
                    <TableCell>
                      <div className="flex items-center gap-2">
                        <span className="font-mono">{r.runtime}</span>
                        {r.isDefault ? (
                          <Badge variant="outline">{t("customImages:targets.default")}</Badge>
                        ) : null}
                      </div>
                    </TableCell>
                    <TableCell className="font-mono">{r.platform ?? "—"}</TableCell>
                    <TableCell>
                      {r.latest ? (
                        <BuildLink tenant={tenant} build={r.latest} />
                      ) : (
                        <span className="text-muted-foreground">
                          {t("customImages:targets.notBuilt")}
                        </span>
                      )}
                    </TableCell>
                    <TableCell>
                      {r.succeeded ? (
                        <Link
                          to="/t/$tenantSlug/config/custom-images/builds/$buildId"
                          params={{ tenantSlug: tenant, buildId: r.succeeded.id }}
                          className="font-mono hover:underline"
                        >
                          {r.succeeded.id}
                        </Link>
                      ) : (
                        <span className="text-muted-foreground">—</span>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )}
      </CardContent>
    </Card>
  );
}

function BuildLink({ tenant, build }: { tenant: string; build: CustomImageBuild }) {
  return (
    <Link
      to="/t/$tenantSlug/config/custom-images/builds/$buildId"
      params={{ tenantSlug: tenant, buildId: build.id }}
      className="inline-flex items-center gap-2 hover:underline"
    >
      <span className="sr-only">{build.id}</span>
      <StatusBadge kind="imageBuild" status={build.status} />
      {build.status === "rejected" && build.scan_status === "blocked" ? (
        <StatusBadge kind="imageScan" status={build.scan_status} />
      ) : null}
    </Link>
  );
}
