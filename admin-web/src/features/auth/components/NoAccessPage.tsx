import type { components } from "@opengent/sdk";
import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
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
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { signOut } from "~/features/auth/session";

type NoAccessPageProps = { me: components["schemas"]["Me"]; tenantSlug?: string };

/** 没有管理功能（项目成员）或不属于该租户：提示使用客户端，可切换到其他租户或退出。 */
export function NoAccessPage({ me, tenantSlug }: NoAccessPageProps) {
  const { t } = useTranslation(["auth", "common"]);
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const current = me.tenants.find((m) => m.slug === tenantSlug);
  const others = me.tenants.filter((m) => m.slug !== tenantSlug && m.status === "active");

  const onSignOut = async () => {
    await signOut().catch(() => undefined);
    queryClient.clear();
    await navigate({ to: "/login" });
  };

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
          {others.length > 0 ? (
            <CardContent className="flex flex-col gap-2">
              <p className="text-xs text-muted-foreground">{t("auth:noAccess.switch")}</p>
              {others.map((m) => (
                <Button
                  key={m.id}
                  variant="outline"
                  className="justify-start"
                  render={<Link to="/t/$tenantSlug" params={{ tenantSlug: m.slug }} />}
                >
                  {m.name}
                </Button>
              ))}
            </CardContent>
          ) : null}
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
