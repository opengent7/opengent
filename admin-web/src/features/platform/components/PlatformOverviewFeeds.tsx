import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowRightIcon, CircleCheckIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { signupRequestsQuery } from "~/features/platform/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Runtime = components["schemas"]["RuntimeVersion"];
type Agent = components["schemas"]["AgentDefinition"];
type ImageBuilds = components["schemas"]["PlatformOverviewImageBuilds"];

type PlatformOverviewFeedsProps = {
  runtimes: Runtime[];
  runtimesPending: boolean;
  runtimesError: Error | null;
  agents: Agent[];
  agentsPending: boolean;
  agentsError: Error | null;
  imageBuilds?: ImageBuilds;
  overviewPending: boolean;
};

const FEED_LIMIT = 5;

export function PlatformOverviewFeeds({
  runtimes,
  runtimesPending,
  runtimesError,
  agents,
  agentsPending,
  agentsError,
  imageBuilds,
  overviewPending,
}: PlatformOverviewFeedsProps) {
  const { t } = useTranslation(["platform"]);
  const { formatDate } = useTimeZoneFormats();
  const signups = useQuery(signupRequestsQuery("pending_approval"));
  const pendingSignups = (signups.data?.items ?? []).slice(0, FEED_LIMIT);
  const topRuntimes = runtimes.slice(0, FEED_LIMIT);
  const catalogAgents = agents;

  return (
    <div className="grid gap-5 @3xl:grid-cols-2 @5xl:grid-cols-3">
      <Card>
        <CardHeader className="border-b">
          <CardTitle>{t("platform:overview.feeds.signupsAndTenants")}</CardTitle>
          <CardAction>
            <Link
              to="/platform/signup-requests"
              className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
            >
              {t("platform:overview.feeds.reviewSignups")}
              <ArrowRightIcon className="size-3.5" />
            </Link>
          </CardAction>
        </CardHeader>
        <CardContent>
          {signups.isPending ? (
            <FeedSkeleton />
          ) : signups.isError ? (
            <ErrorAlert error={signups.error} onRetry={() => void signups.refetch()} />
          ) : pendingSignups.length === 0 ? (
            <p className="flex items-center gap-2 text-xs text-muted-foreground">
              <CircleCheckIcon className="size-4 text-success-foreground" />
              {t("platform:overview.allGood")}
            </p>
          ) : (
            <ul
              className="flex flex-col divide-y text-sm"
              aria-label={t("platform:overview.feeds.signupsAndTenants")}
            >
              {pendingSignups.map((req) => (
                <li
                  key={req.id}
                  className="flex items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                >
                  <div className="flex min-w-0 flex-col gap-0.5">
                    <span className="truncate font-medium">{req.tenant_name}</span>
                    <span className="truncate text-xs text-muted-foreground">
                      {req.email} · {formatDate(req.created_at)}
                    </span>
                  </div>
                  <StatusBadge kind="signup" status={req.status} />
                </li>
              ))}
            </ul>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="border-b">
          <CardTitle>{t("platform:overview.feeds.runtimes")}</CardTitle>
          <CardAction>
            <Link
              to="/platform/runtimes"
              className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
            >
              {t("platform:overview.feeds.viewAll")}
              <ArrowRightIcon className="size-3.5" />
            </Link>
          </CardAction>
        </CardHeader>
        <CardContent>
          {runtimesPending ? (
            <FeedSkeleton />
          ) : runtimesError ? (
            <ErrorAlert error={runtimesError} />
          ) : topRuntimes.length === 0 ? (
            <p className="text-xs text-muted-foreground">{t("platform:overview.feeds.empty")}</p>
          ) : (
            <ul
              className="flex flex-col divide-y text-sm"
              aria-label={t("platform:overview.feeds.runtimes")}
            >
              {topRuntimes.map((rt) => (
                <li
                  key={rt.id}
                  className="flex items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                >
                  <div className="flex min-w-0 items-center gap-2">
                    <span className="truncate font-mono font-medium">{rt.version}</span>
                    {rt.is_default ? (
                      <Badge variant="secondary">{t("platform:overview.feeds.defaultBadge")}</Badge>
                    ) : null}
                  </div>
                  <StatusBadge kind="runtime" status={rt.status} />
                </li>
              ))}
            </ul>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="border-b">
          <CardTitle>{t("platform:overview.feeds.agentsAndBuilds")}</CardTitle>
          <CardAction>
            <Link
              to="/platform/agents"
              className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
            >
              {t("platform:overview.feeds.viewAll")}
              <ArrowRightIcon className="size-3.5" />
            </Link>
          </CardAction>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          {agentsPending || overviewPending ? (
            <FeedSkeleton />
          ) : agentsError ? (
            <ErrorAlert error={agentsError} />
          ) : (
            <>
              {catalogAgents.length === 0 ? (
                <p className="text-xs text-muted-foreground">
                  {t("platform:overview.feeds.empty")}
                </p>
              ) : (
                <ul
                  className="flex flex-col divide-y text-sm"
                  aria-label={t("platform:overview.feeds.agentsAndBuilds")}
                >
                  {catalogAgents.map((agent) => (
                    <li
                      key={agent.id}
                      className="flex items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                    >
                      <div className="flex min-w-0 flex-col gap-0.5">
                        <span className="truncate font-medium">{agent.display_name}</span>
                        <span className="truncate font-mono text-xs text-muted-foreground">
                          {agent.executable}
                        </span>
                      </div>
                      <Badge variant={agent.kind !== "acp" ? "secondary" : "outline"}>
                        {agent.kind !== "acp"
                          ? t("platform:overview.feeds.agentDefaultEnabled")
                          : t("platform:overview.feeds.agentOptIn")}
                      </Badge>
                    </li>
                  ))}
                </ul>
              )}
              {imageBuilds ? (
                <div className="flex items-center justify-between gap-2 rounded-lg bg-muted/50 px-3 py-2 text-xs">
                  <span className="text-muted-foreground tabular-nums">
                    {t("platform:overview.feeds.imageBuildSummary", {
                      active: imageBuilds.active,
                      failed: imageBuilds.failed_24h,
                    })}
                  </span>
                  <Link
                    to="/platform/image-build"
                    search={{ tab: "queue" }}
                    className="inline-flex items-center gap-1 font-medium text-foreground hover:underline"
                  >
                    {t("platform:overview.feeds.openBuildQueue")}
                    <ArrowRightIcon className="size-3" />
                  </Link>
                </div>
              ) : null}
            </>
          )}
        </CardContent>
      </Card>
    </div>
  );
}

function FeedSkeleton() {
  return (
    <div className="flex flex-col gap-3">
      {Array.from({ length: 4 }, (_, i) => (
        <Skeleton key={i} className="h-8" />
      ))}
    </div>
  );
}
