import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import { modelGatewayKeys, type RouteGroup } from "~/features/model-gateway/api";
import { gatewayErrorMessage, isVersionConflict } from "~/features/model-gateway/errors";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { useApiMutation } from "~/hooks/useApiMutation";

type RouteGroupProjectsCardProps = { tenant: string; group: RouteGroup };

export function RouteGroupProjectsCard({ tenant, group: g }: RouteGroupProjectsCardProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const [projects, setProjects] = useState<string[]>(g.allowed_project_ids);
  const [scopeValid, setScopeValid] = useState(true);
  const [error, setError] = useState<unknown>(null);
  const changed =
    projects.length !== g.allowed_project_ids.length ||
    projects.some((id) => !g.allowed_project_ids.includes(id));
  const save = useApiMutation({
    mutationFn: () =>
      api.modelRouteGroups.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { route_group: g.id },
        body: { allowed_project_ids: projects, expected_version: g.draft_version },
      }),
    invalidate: [
      modelGatewayKeys.routeGroup(tenant, g.id),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.globalHealth(tenant),
    ],
    success: t("modelGateway:projects.saved"),
    toastError: false,
  });
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("modelGateway:projects.title")}</CardTitle>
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
          onValidChange={setScopeValid}
        />
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          size="sm"
          disabled={!changed || !scopeValid || save.isPending}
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
