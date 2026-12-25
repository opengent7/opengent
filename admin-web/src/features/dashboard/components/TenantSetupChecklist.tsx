import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CheckCircle2Icon, CircleAlertIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { useCan } from "~/features/access/useCan";
import { instanceClassesQuery, providersQuery } from "~/features/config/api";
import { gatewayProvidersPageQuery, routeGroupsProbeQuery } from "~/features/model-gateway/api";
import { tenantProjectsQuery, tenantQuery } from "~/features/tenants/api";

type Target = components["schemas"]["Target"];

type TenantSetupChecklistProps = {
  tenant: string;
  targets: readonly Target[] | undefined;
  instanceCount?: number;
  instanceCountPending?: boolean;
};

type SetupRoute =
  | "/t/$tenantSlug/targets"
  | "/t/$tenantSlug/config/instance-classes"
  | "/t/$tenantSlug/projects"
  | "/t/$tenantSlug/instances"
  | "/t/$tenantSlug/users"
  | "/t/$tenantSlug/config/model-gateway"
  | "/t/$tenantSlug/config/route-groups"
  | "/t/$tenantSlug/config/model-providers";

type CheckItem = {
  key: string;
  done: boolean;
  title: string;
  description: string;
  actionLabel: string;
  to: SetupRoute;
};

export function TenantSetupChecklist({
  tenant,
  targets,
  instanceCount,
  instanceCountPending = false,
}: TenantSetupChecklistProps) {
  const { t } = useTranslation("dashboard");
  const canConfig = useCan("config.view");
  const canGateway = useCan("model_gateway.manage");
  const canUsers = useCan("users.view");
  const shouldCheck =
    canConfig &&
    Boolean(targets) &&
    !instanceCountPending &&
    !(instanceCount !== undefined && instanceCount > 0);
  const tenantDetail = useQuery({ ...tenantQuery(tenant), enabled: shouldCheck });
  const useGateway = tenantDetail.data?.security_policy.instance_model_gateway ?? true;
  const preferGateway = useGateway && canGateway;
  const classes = useQuery({ ...instanceClassesQuery(tenant), enabled: shouldCheck });
  const projects = useQuery({ ...tenantProjectsQuery(tenant), enabled: shouldCheck });
  const providers = useQuery({
    ...providersQuery(tenant),
    enabled: shouldCheck && tenantDetail.data !== undefined && !preferGateway,
  });
  const gatewayProviders = useQuery({
    ...gatewayProvidersPageQuery(tenant),
    enabled: shouldCheck && canGateway,
  });
  const routeGroups = useQuery({
    ...routeGroupsProbeQuery(tenant),
    enabled: shouldCheck && canGateway,
  });

  if (
    !shouldCheck ||
    !targets ||
    !tenantDetail.data ||
    !classes.data ||
    !projects.data ||
    tenantDetail.isError ||
    classes.isError ||
    projects.isError ||
    (!preferGateway && (!providers.data || providers.isError)) ||
    (preferGateway &&
      (routeGroups.isPending ||
        gatewayProviders.isPending ||
        routeGroups.isError ||
        gatewayProviders.isError))
  ) {
    return null;
  }

  const readyTargets = targets.filter((x) => x.status === "ready");
  const hasReadyTarget = readyTargets.length > 0;
  const targetTypes = Array.from(
    new Set((readyTargets.length > 0 ? readyTargets : targets).map((x) => x.type)),
  );
  const hasMatchingClass =
    targetTypes.length > 0 &&
    targetTypes.every((type) =>
      classes.data.items.some((cls) => cls.allowed_target_types.includes(type)),
    );
  const hasProjectWithMember = projects.data.some(
    (p) => p.status === "active" && p.member_count > 0,
  );
  const hasGatewayProvider = (gatewayProviders.data?.items ?? []).length > 0;
  const hasPublishedRouteGroup = (routeGroups.data?.items ?? []).some(
    (g) => g.status === "published",
  );
  const hasModel = preferGateway
    ? hasPublishedRouteGroup
    : (providers.data?.items.length ?? 0) > 0 || hasPublishedRouteGroup;
  const needsRouteGroupOnly = preferGateway && hasGatewayProvider && !hasPublishedRouteGroup;

  const items: CheckItem[] = [
    {
      key: "target",
      done: hasReadyTarget,
      title: t("setup.targetTitle"),
      description: t("setup.targetDescription"),
      actionLabel: t("setup.targetAction"),
      to: "/t/$tenantSlug/targets",
    },
    {
      key: "class",
      done: hasMatchingClass,
      title: t("setup.classTitle"),
      description: t("setup.classDescription"),
      actionLabel: t("setup.classAction"),
      to: "/t/$tenantSlug/config/instance-classes",
    },
    {
      key: "project",
      done: hasProjectWithMember,
      title: t("setup.projectTitle"),
      description: t("setup.projectDescription"),
      actionLabel: t("setup.projectAction"),
      to: "/t/$tenantSlug/projects",
    },
    {
      key: "model",
      done: hasModel,
      title: needsRouteGroupOnly
        ? t("setup.routeGroupOnlyTitle")
        : preferGateway
          ? t("setup.modelGatewayTitle")
          : t("setup.modelTitle"),
      description: needsRouteGroupOnly
        ? t("setup.routeGroupOnlyDescription")
        : preferGateway
          ? t("setup.modelGatewayDescription")
          : t("setup.modelDescription"),
      actionLabel: needsRouteGroupOnly
        ? t("setup.routeGroupOnlyAction")
        : preferGateway
          ? t("setup.modelGatewayAction")
          : t("setup.modelAction"),
      to: needsRouteGroupOnly
        ? "/t/$tenantSlug/config/route-groups"
        : preferGateway
          ? "/t/$tenantSlug/config/model-gateway"
          : "/t/$tenantSlug/config/model-providers",
    },
    ...(instanceCount !== undefined
      ? [
          {
            key: "instance",
            done: instanceCount > 0,
            title: t("setup.instanceTitle"),
            description: t("setup.instanceDescription"),
            actionLabel: t("setup.instanceAction"),
            to: "/t/$tenantSlug/instances" as const,
          },
        ]
      : []),
  ];

  const completed = items.filter((i) => i.done).length;
  if (completed === items.length) return null;

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("setup.title")}</CardTitle>
        <CardDescription>
          {t("setup.description", { done: completed, total: items.length })}
        </CardDescription>
      </CardHeader>
      <CardContent>
        <ul className="divide-y divide-border text-xs">
          {items.map((item) => (
            <li
              key={item.key}
              className="flex items-center justify-between gap-4 py-2.5 first:pt-0 last:pb-0"
            >
              <div className="flex min-w-0 items-start gap-2.5">
                {item.done ? (
                  <CheckCircle2Icon className="mt-0.5 size-4 shrink-0 text-success-foreground" />
                ) : (
                  <CircleAlertIcon className="mt-0.5 size-4 shrink-0 text-warning-foreground" />
                )}
                <div className="min-w-0">
                  <p
                    className={
                      item.done ? "font-medium text-muted-foreground line-through" : "font-medium"
                    }
                  >
                    {item.title}
                  </p>
                  <p className="text-muted-foreground">{item.description}</p>
                </div>
              </div>
              {item.done ? null : (
                <Link
                  to={item.to}
                  params={{ tenantSlug: tenant }}
                  className="inline-flex shrink-0 items-center gap-1 font-medium text-primary hover:underline"
                >
                  {item.actionLabel}
                </Link>
              )}
            </li>
          ))}
        </ul>
        {canUsers ? (
          <div className="mt-3 flex items-center justify-between border-t pt-2.5 text-xs text-muted-foreground">
            <span>{t("setup.inviteMembersHint")}</span>
            <Link
              to="/t/$tenantSlug/users"
              params={{ tenantSlug: tenant }}
              className="inline-flex shrink-0 items-center gap-1 font-medium text-primary hover:underline"
            >
              {t("setup.inviteMembersAction")}
            </Link>
          </div>
        ) : null}
      </CardContent>
    </Card>
  );
}
