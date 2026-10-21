import { useQueryClient } from "@tanstack/react-query";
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
import { Spinner } from "~/components/ui/spinner";
import { modelGatewayKeys, type RouteGroup } from "~/features/model-gateway/api";
import { gatewayErrorMessage, isVersionConflict } from "~/features/model-gateway/errors";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { useApiMutation } from "~/hooks/useApiMutation";

type RouteGroupProjectsCardProps = { tenant: string; group: RouteGroup };

/** 路由组的可用项目（空为全部项目）。发布时校验每个成员的连接都覆盖这些项目。 */
export function RouteGroupProjectsCard({ tenant, group: g }: RouteGroupProjectsCardProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const [projects, setProjects] = useState<string[]>(g.allowed_project_ids);
  const [error, setError] = useState<unknown>(null);
  const changed =
    projects.length !== g.allowed_project_ids.length ||
    projects.some((id) => !g.allowed_project_ids.includes(id));
  const save = useApiMutation({
    mutationFn: () =>
      api.modelRouteGroups.update({
        path: { route_group: g.id },
        body: { allowed_project_ids: projects, expected_version: g.draft_version },
      }),
    invalidate: [modelGatewayKeys.routeGroup(tenant, g.id), modelGatewayKeys.routeGroups(tenant)],
    success: t("modelGateway:projects.saved"),
    error: (err) => gatewayErrorMessage(err, "routeGroupDraft"),
  });
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("modelGateway:projects.title")}</CardTitle>
        <CardDescription>{t("modelGateway:projects.description")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {error ? (
          <ErrorAlert error={error} message={gatewayErrorMessage(error, "routeGroupDraft")} />
        ) : null}
        <ProjectScopePicker
          tenant={tenant}
          idPrefix="mrg-project"
          label={t("modelGateway:projects.title")}
          value={projects}
          onChange={setProjects}
        />
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          size="sm"
          disabled={!changed || save.isPending}
          onClick={() => {
            setError(null);
            save.mutate(undefined, {
              onError: (err) => {
                setError(err);
                if (isVersionConflict(err)) {
                  void queryClient.invalidateQueries({
                    queryKey: modelGatewayKeys.routeGroup(tenant, g.id),
                  });
                }
              },
            });
          }}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
