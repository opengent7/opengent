import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { FlaskConicalIcon, PlusIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent } from "~/components/ui/card";
import {
  Empty,
  EmptyContent,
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
import { evalSuitesQuery } from "~/features/agent-eval/api";
import { CreateSuiteDialog } from "~/features/agent-eval/components/CreateSuiteDialog";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { formatDateTime } from "~/lib/format";

type EvalSuitesPageProps = {
  tenant: string;
  projectId?: string;
};

export function EvalSuitesPage({ tenant, projectId }: EvalSuitesPageProps) {
  const { t } = useTranslation(["agentEval", "common", "nav"]);
  const navigate = useNavigate();
  const [creating, setCreating] = useState(false);

  const suitesQuery = useQuery(evalSuitesQuery(tenant, projectId));
  const projectsQuery = useQuery(tenantProjectsQuery(tenant));
  const projectNames = new Map((projectsQuery.data ?? []).map((p) => [p.id, p.name]));
  const items = suitesQuery.data?.items ?? [];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.agentEval")}
        description={t("nav:descriptions.agentEval")}
        actions={
          <Button size="sm" onClick={() => setCreating(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("agentEval:suites.create")}
          </Button>
        }
      />

      <div className="flex flex-wrap items-center gap-3">
        <FilterSelect
          label={t("agentEval:suites.columns.project")}
          allLabel={t("agentEval:allProjects")}
          value={projectId}
          options={(projectsQuery.data ?? []).map((p) => ({ value: p.id, label: p.name }))}
          onChange={(v) =>
            void navigate({
              to: "/t/$tenantSlug/eval",
              params: { tenantSlug: tenant },
              search: { project: v },
              replace: true,
            })
          }
        />
      </div>

      {suitesQuery.error ? (
        <ErrorAlert error={suitesQuery.error} onRetry={() => void suitesQuery.refetch()} />
      ) : null}

      <Card>
        <CardContent className="p-0">
          {suitesQuery.isPending ? (
            <div className="flex flex-col gap-3 p-6">
              <Skeleton className="h-8 w-full" />
              <Skeleton className="h-8 w-full" />
            </div>
          ) : items.length === 0 ? (
            <Empty>
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <FlaskConicalIcon />
                </EmptyMedia>
                <EmptyTitle>{t("agentEval:suites.emptyTitle")}</EmptyTitle>
                <EmptyDescription>{t("agentEval:suites.emptyDescription")}</EmptyDescription>
              </EmptyHeader>
              <EmptyContent>
                <Button size="sm" onClick={() => setCreating(true)}>
                  <PlusIcon data-icon="inline-start" />
                  {t("agentEval:suites.create")}
                </Button>
              </EmptyContent>
            </Empty>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("agentEval:suites.columns.name")}</TableHead>
                  <TableHead>{t("agentEval:suites.columns.project")}</TableHead>
                  <TableHead>{t("agentEval:suites.columns.seed")}</TableHead>
                  <TableHead>{t("agentEval:suites.columns.verify")}</TableHead>
                  <TableHead>{t("agentEval:suites.columns.capture")}</TableHead>
                  <TableHead>{t("agentEval:suites.columns.createdAt")}</TableHead>
                  <TableHead className="text-right">
                    {t("agentEval:suites.columns.actions")}
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((suite) => {
                  const cmdText = suite.verify_recipe?.command?.join(" ");
                  return (
                    <TableRow key={suite.id}>
                      <TableCell>
                        <div className="flex flex-col gap-0.5">
                          <Link
                            to="/t/$tenantSlug/eval/suites/$suiteId"
                            params={{ tenantSlug: tenant, suiteId: suite.id }}
                            className="font-medium text-foreground hover:underline"
                          >
                            {suite.name}
                          </Link>
                          {suite.description ? (
                            <span className="line-clamp-1 text-xs text-muted-foreground">
                              {suite.description}
                            </span>
                          ) : null}
                        </div>
                      </TableCell>
                      <TableCell>
                        {projectNames.get(suite.project_id) ?? suite.project_id}
                      </TableCell>
                      <TableCell>
                        <div className="flex flex-col gap-0.5">
                          <Badge variant="outline" className="w-fit">
                            {t(`agentEval:seedKinds.${suite.seed_kind}`)}
                          </Badge>
                          <span className="max-w-[260px] truncate font-mono text-xs text-muted-foreground">
                            {suite.seed_ref}
                          </span>
                        </div>
                      </TableCell>
                      <TableCell>
                        {cmdText ? (
                          <span className="max-w-[200px] truncate font-mono text-xs">
                            {cmdText}
                          </span>
                        ) : (
                          <span className="text-xs text-muted-foreground">
                            {t("agentEval:suites.noVerifyRecipe")}
                          </span>
                        )}
                      </TableCell>
                      <TableCell>
                        <Badge variant={suite.capture_enabled ? "secondary" : "outline"}>
                          {suite.capture_enabled
                            ? t("agentEval:suites.captureOn", { epoch: suite.capture_epoch })
                            : t("agentEval:suites.captureOff", { epoch: suite.capture_epoch })}
                        </Badge>
                      </TableCell>
                      <TableCell className="text-xs text-muted-foreground">
                        {formatDateTime(suite.created_at)}
                      </TableCell>
                      <TableCell className="text-right">
                        <Button
                          size="xs"
                          variant="outline"
                          render={
                            <Link
                              to="/t/$tenantSlug/eval/suites/$suiteId"
                              params={{ tenantSlug: tenant, suiteId: suite.id }}
                            />
                          }
                        >
                          {t("agentEval:suites.open")}
                        </Button>
                      </TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      {creating ? (
        <CreateSuiteDialog
          tenant={tenant}
          defaultProjectId={projectId}
          onClose={() => setCreating(false)}
        />
      ) : null}
    </div>
  );
}
