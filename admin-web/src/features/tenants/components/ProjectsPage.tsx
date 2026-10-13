import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { FolderKanbanIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Skeleton } from "~/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { can, isTenantAdmin } from "~/features/access/permissions";
import { useCurrentAccess } from "~/features/shell/context";
import { tenantProjectsQuery } from "~/features/tenants/api";

/**
 * 项目列表（W2 的最小版本，W3 补充创建、筛选与详情页）：租户管理员看到全部项目，项目管理员只看到自己管理的项目
 * （需求文档 §10.1）。
 */
export function ProjectsPage() {
  const { t } = useTranslation(["shell", "nav"]);
  const access = useCurrentAccess();
  const slug = access?.tenant.slug ?? "";
  const query = useQuery({ ...tenantProjectsQuery(slug), enabled: access !== null });
  if (!access) return null;
  const projects = (query.data ?? []).filter(
    (p) => isTenantAdmin(access) || access.managedProjectIds.includes(p.id),
  );

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.projects")} description={t("nav:descriptions.projects")} />
      {query.isPending ? (
        <div className="flex flex-col gap-2">
          <Skeleton className="h-8" />
          <Skeleton className="h-8" />
          <Skeleton className="h-8" />
        </div>
      ) : query.isError ? (
        <ErrorAlert error={query.error} title={t("shell:projects.error")} />
      ) : projects.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <FolderKanbanIcon />
            </EmptyMedia>
            <EmptyTitle>{t("shell:projects.empty")}</EmptyTitle>
            <EmptyDescription>{t("shell:projects.emptyDescription")}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <div className="rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t("shell:projects.name")}</TableHead>
                <TableHead>{t("shell:projects.slug")}</TableHead>
                <TableHead>{t("shell:projects.status")}</TableHead>
                <TableHead>{t("shell:projects.myRole")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {projects.map((p) => (
                <TableRow key={p.id}>
                  <TableCell className="font-medium">
                    {can(access, "project.manage", { projectId: p.id }) ? (
                      <Link
                        to="/t/$tenantSlug/projects/$projectId"
                        params={{ tenantSlug: slug, projectId: p.id }}
                        className="hover:underline"
                      >
                        {p.name}
                      </Link>
                    ) : (
                      p.name
                    )}
                  </TableCell>
                  <TableCell className="font-mono text-muted-foreground">{p.slug}</TableCell>
                  <TableCell>
                    <Badge variant={p.status === "active" ? "secondary" : "outline"}>
                      {t(`shell:projects.${p.status}`)}
                    </Badge>
                  </TableCell>
                  <TableCell className="text-muted-foreground">
                    {p.my_role ? t(`shell:roles.${p.my_role}`) : "—"}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  );
}
