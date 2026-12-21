import type { components } from "@opengent/sdk";
import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  BarChart3Icon,
  BotIcon,
  KeyIcon,
  KeyRoundIcon,
  MonitorSmartphoneIcon,
  ShieldIcon,
} from "~/components/icons";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { membershipHasAdminAccess } from "~/features/access/permissions";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { signOutAndRedirect } from "~/features/auth/session";

type NoAccessPageProps = { me: components["schemas"]["Me"]; tenantSlug?: string };

export function NoAccessPage({ me, tenantSlug }: NoAccessPageProps) {
  const { t } = useTranslation(["auth", "common", "shell"]);
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const current = me.tenants.find((m) => m.slug === tenantSlug);
  const others = me.tenants.filter(
    (m) =>
      m.slug !== tenantSlug &&
      ((m.status === "active" && membershipHasAdminAccess(m)) ||
        (m.status === "deleting" && m.role === "tenant_admin")),
  );

  const onSignOut = () => signOutAndRedirect(queryClient, navigate);

  return (
    <AuthLayout>
      {() => (
        <Card>
          <CardHeader>
            <CardTitle>{t("auth:noAccess.title")}</CardTitle>
            <CardDescription>
              {tenantSlug
                ? t("auth:noAccess.description", { tenant: current?.name ?? tenantSlug })
                : t("auth:noAccess.noTenant")}
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 text-sm">
              <dt className="text-muted-foreground">{t("auth:noAccess.signedInAs")}</dt>
              <dd className="truncate" data-testid="no-access-account">
                {me.user.name && me.user.name !== me.user.email ? (
                  <>
                    {me.user.name} <span className="text-muted-foreground">{me.user.email}</span>
                  </>
                ) : (
                  me.user.email
                )}
              </dd>
              {current ? (
                <>
                  <dt className="text-muted-foreground">{t("auth:noAccess.role")}</dt>
                  <dd className="truncate">
                    {t(`auth:invite.roles.${current.role}`, { defaultValue: current.role })}
                  </dd>
                </>
              ) : null}
            </dl>
            {me.user.is_super_admin ? (
              <Button nativeButton={false} render={<Link to="/platform" />}>
                <ShieldIcon data-icon="inline-start" />
                {t("auth:noAccess.goPlatform")}
              </Button>
            ) : null}
            {others.length > 0 ? (
              <div className="flex flex-col gap-2">
                <p className="text-xs text-muted-foreground">{t("auth:noAccess.switch")}</p>
                {others.map((m) => (
                  <Button
                    key={m.id}
                    variant="outline"
                    className="justify-start"
                    nativeButton={false}
                    render={
                      m.status === "deleting" ? (
                        <Link to="/t/$tenantSlug/settings" params={{ tenantSlug: m.slug }} />
                      ) : (
                        <Link to="/t/$tenantSlug" params={{ tenantSlug: m.slug }} />
                      )
                    }
                  >
                    {m.name}
                  </Button>
                ))}
              </div>
            ) : null}
            <div className="flex flex-col gap-2">
              <p className="text-xs text-muted-foreground">{t("auth:noAccess.personalTools")}</p>
              <div className="flex flex-wrap gap-2">
                <Button
                  variant="outline"
                  size="sm"
                  nativeButton={false}
                  render={<Link to="/account/model-keys" />}
                >
                  <BotIcon data-icon="inline-start" />
                  {t("shell:userMenu.modelKeys")}
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  nativeButton={false}
                  render={<Link to="/account/api-tokens" />}
                >
                  <KeyIcon data-icon="inline-start" />
                  {t("shell:userMenu.apiTokens")}
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  nativeButton={false}
                  render={<Link to="/account/llm-usage" />}
                >
                  <BarChart3Icon data-icon="inline-start" />
                  {t("shell:userMenu.myLlmUsage")}
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  nativeButton={false}
                  render={<Link to="/account/sessions" />}
                >
                  <MonitorSmartphoneIcon data-icon="inline-start" />
                  {t("shell:userMenu.sessions")}
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  nativeButton={false}
                  render={<Link to="/account/password" />}
                >
                  <KeyRoundIcon data-icon="inline-start" />
                  {t("shell:userMenu.changePassword")}
                </Button>
              </div>
            </div>
          </CardContent>
          <CardFooter className="justify-end">
            <Button variant="ghost" onClick={onSignOut}>
              {t("common:actions.signOut")}
            </Button>
          </CardFooter>
        </Card>
      )}
    </AuthLayout>
  );
}
