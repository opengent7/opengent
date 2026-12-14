import type { components } from "@opengent/sdk";
import { Link } from "@tanstack/react-router";
import { ArrowRightIcon, CheckCircle2Icon, CircleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { envDomainIsLocalOnPublicSite } from "~/features/platform/sameSite";

type Runtime = components["schemas"]["RuntimeVersion"];
type SystemSettings = components["schemas"]["SystemSettings"];

type PlatformSetupChecklistProps = {
  runtimes: readonly Runtime[] | undefined;
  settings: SystemSettings | undefined;
};

type CheckLink =
  | { to: "/platform/runtimes"; search?: { tab?: "policy" } }
  | { to: "/platform/settings"; search?: undefined };

type CheckItem = {
  key: string;
  done: boolean;
  title: string;
  description: string;
  actionLabel: string;
  link: CheckLink;
};

export function PlatformSetupChecklist({ runtimes, settings }: PlatformSetupChecklistProps) {
  const { t } = useTranslation("platform");
  if (!runtimes || !settings) return null;

  const hasDefaultRuntime = runtimes.some((r) => r.is_default && r.status === "published");
  const envDomainReady = !envDomainIsLocalOnPublicSite(settings.public_url, settings.env_domain);
  const verificationReady = Boolean(
    settings.verification?.tenant_id &&
    settings.verification?.project_id &&
    settings.verification?.owner_id,
  );

  const items: CheckItem[] = [
    {
      key: "runtime",
      done: hasDefaultRuntime,
      title: t("overview.setup.runtimeTitle"),
      description: t("overview.setup.runtimeDescription"),
      actionLabel: t("overview.setup.runtimeAction"),
      link: { to: "/platform/runtimes" },
    },
    {
      key: "envDomain",
      done: envDomainReady,
      title: t("overview.setup.envDomainTitle"),
      description: t("overview.setup.envDomainDescription"),
      actionLabel: t("overview.setup.envDomainAction"),
      link: { to: "/platform/settings" },
    },
    {
      key: "verification",
      done: verificationReady,
      title: t("overview.setup.verificationTitle"),
      description: t("overview.setup.verificationDescription"),
      actionLabel: t("overview.setup.verificationAction"),
      link: { to: "/platform/runtimes", search: { tab: "policy" } },
    },
  ];

  const completed = items.filter((i) => i.done).length;
  if (completed === items.length) return null;

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("overview.setup.title")}</CardTitle>
        <CardDescription>
          {t("overview.setup.description", { done: completed, total: items.length })}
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
                  to={item.link.to}
                  search={item.link.search}
                  className="inline-flex shrink-0 items-center gap-1 font-medium text-primary hover:underline"
                >
                  {item.actionLabel}
                  <ArrowRightIcon className="size-3" />
                </Link>
              )}
            </li>
          ))}
        </ul>
      </CardContent>
    </Card>
  );
}
