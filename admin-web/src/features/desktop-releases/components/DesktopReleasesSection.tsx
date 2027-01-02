import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { MonitorDownIcon, PlusIcon, RotateCcwIcon, TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { runtimeCatalogQuery } from "~/api/runtimes";
import { CopyButton } from "~/components/CopyButton";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { HelpTip } from "~/components/HelpTip";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import {
  desktopReleaseKeys,
  desktopReleasePolicyQuery,
  desktopReleasesQuery,
} from "~/features/desktop-releases/api";
import {
  type DesktopPolicyErrors,
  validateDesktopPolicy,
} from "~/features/desktop-releases/schema";
import { useReportDirty } from "~/features/platform/components/SettingsCardForm";
import { findDesktopPolicyMismatches } from "~/features/platform/desktopPolicyAlignment";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Release = components["schemas"]["DesktopRelease"];
type Policy = components["schemas"]["DesktopChannelPolicy"];
type PolicyUpdate = components["schemas"]["DesktopChannelPolicyUpdate"];

const CHANNELS: readonly Release["channel"][] = ["stable", "beta"];
const PLATFORMS: readonly Release["platform"][] = ["mac", "win", "linux"];
const MAX_VERSION_SUGGESTIONS = 50;
const EMPTY_VERSIONS: readonly string[] = [];

const loadCreateDesktopReleaseDialog = () =>
  import("~/features/desktop-releases/components/CreateDesktopReleaseDialog").then((m) => ({
    default: m.CreateDesktopReleaseDialog,
  }));

function groupVersionsByChannel(
  releases: readonly Release[] | undefined,
): Map<Release["channel"], string[]> {
  const sets = new Map<Release["channel"], Set<string>>();
  for (const r of releases ?? []) {
    let set = sets.get(r.channel);
    if (!set) {
      set = new Set<string>();
      sets.set(r.channel, set);
    }
    set.add(r.version);
  }
  const byChannel = new Map<Release["channel"], string[]>();
  for (const [channel, set] of sets) {
    byChannel.set(channel, Array.from(set));
  }
  return byChannel;
}

function selectSuggestedVersions(versions: readonly string[], query: string): readonly string[] {
  if (versions.length <= MAX_VERSION_SUGGESTIONS) return versions;
  const needle = query.trim().toLowerCase();
  if (!needle) return versions.slice(0, MAX_VERSION_SUGGESTIONS);
  const prefix: string[] = [];
  const contains: string[] = [];
  for (const v of versions) {
    const lower = v.toLowerCase();
    if (lower.startsWith(needle)) {
      prefix.push(v);
      if (prefix.length >= MAX_VERSION_SUGGESTIONS) return prefix;
    } else if (
      prefix.length + contains.length < MAX_VERSION_SUGGESTIONS &&
      lower.includes(needle)
    ) {
      contains.push(v);
    }
  }
  return prefix.concat(contains).slice(0, MAX_VERSION_SUGGESTIONS);
}

export function DesktopReleasesSection() {
  const { t } = useTranslation(["platform", "common"]);
  const { formatDate } = useTimeZoneFormats();
  const [channelFilter, setChannelFilter] = useState<Release["channel"] | undefined>();
  const [platformFilter, setPlatformFilter] = useState<Release["platform"] | undefined>();
  const [cursor, setCursor] = useState<string | undefined>();
  const releases = useQuery(desktopReleasesQuery(channelFilter, cursor));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    releases.data?.next_page_token,
    releases.isPlaceholderData,
    { list: "desktop_releases", channel: channelFilter ?? "" },
  );
  const policies = useQuery(desktopReleasePolicyQuery());
  const runtimes = useQuery(runtimeCatalogQuery());
  const runtimeMismatches = findDesktopPolicyMismatches(runtimes.data?.items, policies.data?.items);
  const pageItems = releases.data?.items;
  const versionsByChannel = groupVersionsByChannel(pageItems);
  const [creating, setCreating] = useState(false);
  const hasFilters = Boolean(channelFilter || platformFilter);
  const filteredReleases = pageItems
    ? platformFilter
      ? pageItems.filter((row) => row.platform === platformFilter)
      : pageItems
    : undefined;
  const resetFilters = () => {
    setChannelFilter(undefined);
    setPlatformFilter(undefined);
    setCursor(undefined);
  };
  const columns: ColumnDef<Release>[] = [
    {
      id: "version",
      header: t("platform:desktop.version"),
      cell: ({ row }) => <span className="font-mono">{row.original.version}</span>,
    },
    {
      id: "channel",
      header: t("platform:desktop.channel"),
      cell: ({ row }) => (
        <Badge variant="outline">{t(`platform:desktop.channels.${row.original.channel}`)}</Badge>
      ),
    },
    {
      id: "platform",
      header: t("platform:desktop.platformArch"),
      cell: ({ row }) =>
        t("platform:desktop.platformArchValue", {
          platform: t(`platform:desktop.platforms.${row.original.platform}`),
          arch: row.original.arch,
        }),
    },
    {
      id: "staging",
      header: t("platform:desktop.staging"),
      meta: { className: "tabular-nums" },
      cell: ({ row }) =>
        t("platform:desktop.percentage", { value: row.original.staging_percentage }),
    },
    {
      id: "created",
      header: t("platform:desktop.created"),
      cell: ({ row }) => formatDate(row.original.created_at),
    },
  ];
  return (
    <section className="flex flex-col gap-4" aria-labelledby="desktop-releases-title">
      {runtimeMismatches.length > 0 ? (
        <Alert data-testid="desktop-runtime-policy-warning">
          <TriangleAlertIcon />
          <AlertTitle>{t("platform:runtimes.desktopPolicyWarning.title")}</AlertTitle>
          <AlertDescription className="flex flex-col gap-1.5">
            <p>{t("platform:runtimes.desktopPolicyWarning.description")}</p>
            <ul className="list-disc pl-4 text-xs">
              {runtimeMismatches.map((m) => (
                <li key={`${m.runtimeVersion}:${m.channel}:${m.reason}`}>
                  {t(`platform:runtimes.desktopPolicyWarning.${m.reason}`, {
                    runtime: m.runtimeVersion,
                    required: m.requiredClient,
                    channel: t(`platform:desktop.channels.${m.channel}`),
                    actual: m.actual ?? "",
                  })}
                </li>
              ))}
            </ul>
          </AlertDescription>
        </Alert>
      ) : null}
      <Card>
        <CardHeader>
          <CardTitle id="desktop-releases-title">{t("platform:desktop.title")}</CardTitle>
          <CardAction>
            <Button size="sm" onClick={() => setCreating(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("platform:desktop.register")}
            </Button>
          </CardAction>
        </CardHeader>
        <CardContent>
          <DataTable
            columns={columns}
            data={filteredReleases}
            isPending={releases.isPending}
            isRefreshing={releases.isFetching && releases.isPlaceholderData}
            error={releases.error}
            onRetry={() => void releases.refetch()}
            getRowId={(row) => row.id}
            pagination={pagination}
            toolbar={
              <div className="flex flex-wrap items-center gap-2">
                <FilterSelect
                  label={t("platform:desktop.channel")}
                  allLabel={t("platform:desktop.allChannels")}
                  value={channelFilter}
                  options={CHANNELS.map((c) => ({
                    value: c,
                    label: t(`platform:desktop.channels.${c}`),
                  }))}
                  onChange={(v) => {
                    setChannelFilter(v as Release["channel"] | undefined);
                    setCursor(undefined);
                  }}
                />
                <FilterSelect
                  label={t("platform:desktop.platform")}
                  allLabel={t("platform:desktop.allPlatforms")}
                  value={platformFilter}
                  options={PLATFORMS.map((p) => ({
                    value: p,
                    label: t(`platform:desktop.platforms.${p}`),
                  }))}
                  onChange={(v) => setPlatformFilter(v as Release["platform"] | undefined)}
                />
                {hasFilters ? (
                  <Button variant="ghost" size="sm" onClick={resetFilters}>
                    <RotateCcwIcon data-icon="inline-start" />
                    {t("common:actions.resetFilters")}
                  </Button>
                ) : null}
              </div>
            }
            hasFilters={hasFilters}
            onResetFilters={resetFilters}
            empty={{
              icon: MonitorDownIcon,
              title: t("platform:desktop.empty"),
              description: t("platform:desktop.emptyDescription"),
              action: (
                <Button size="sm" onClick={() => setCreating(true)}>
                  <PlusIcon data-icon="inline-start" />
                  {t("platform:desktop.emptyAction")}
                </Button>
              ),
            }}
          />
        </CardContent>
      </Card>
      {creating ? (
        <LazyDeferredDialog
          load={loadCreateDesktopReleaseDialog}
          componentProps={{ onClose: () => setCreating(false) }}
          onClose={() => setCreating(false)}
        />
      ) : null}
      {policies.isPending ? (
        <Skeleton className="h-64" />
      ) : policies.isError ? (
        <ErrorAlert error={policies.error} onRetry={() => void policies.refetch()} />
      ) : (
        <div className="grid gap-4 lg:grid-cols-2">
          {policies.data.items.map((policy) => (
            <ChannelPolicyForm
              key={`${policy.channel}:${policy.recommended_version}:${policy.minimum_version}`}
              policy={policy}
              versions={versionsByChannel.get(policy.channel) ?? EMPTY_VERSIONS}
            />
          ))}
        </div>
      )}
    </section>
  );
}

function ChannelPolicyForm({ policy, versions }: { policy: Policy; versions: readonly string[] }) {
  const { t } = useTranslation(["platform", "common"]);
  const [filterQuery, setFilterQuery] = useState("");
  const [recommended, setRecommended] = useState(policy.recommended_version);
  const [minimum, setMinimum] = useState(policy.minimum_version);
  const [errors, setErrors] = useState<DesktopPolicyErrors>({});
  const [submitted, setSubmitted] = useState(false);

  const isDirty = recommended !== policy.recommended_version || minimum !== policy.minimum_version;
  useReportDirty(isDirty);

  const save = useApiMutation({
    mutationFn: (body: PolicyUpdate) =>
      api.desktopReleases.updatePolicy({ path: { channel: policy.channel }, body }),
    invalidate: [desktopReleaseKeys.policy()],
    success: t("platform:desktop.saved"),
    toastError: false,
  });

  const listId = `desktop-${policy.channel}-versions`;
  const needsFilter = versions.length > MAX_VERSION_SUGGESTIONS;
  const suggestedVersions = selectSuggestedVersions(versions, needsFilter ? filterQuery : "");

  const revalidateIfSubmitted = (nextRec: string, nextMin: string) => {
    if (!submitted) return;
    const res = validateDesktopPolicy({
      recommended_version: nextRec,
      minimum_version: nextMin,
    });
    setErrors(res.ok ? {} : res.errors);
  };

  const handleSubmit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setSubmitted(true);
    const res = validateDesktopPolicy({
      recommended_version: recommended,
      minimum_version: minimum,
    });
    if (!res.ok) {
      setErrors(res.errors);
      return;
    }
    setErrors({});
    save.mutate(res.value);
  };

  return (
    <form
      onSubmit={handleSubmit}
      aria-label={t("platform:desktop.policyTitle", {
        channel: t(`platform:desktop.channels.${policy.channel}`),
      })}
    >
      <Card>
        <CardHeader>
          <CardTitle>
            {t("platform:desktop.policyTitle", {
              channel: t(`platform:desktop.channels.${policy.channel}`),
            })}
          </CardTitle>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            {save.error ? <ErrorAlert error={save.error} /> : null}
            <Field data-invalid={Boolean(errors.recommended_version)}>
              <FieldLabel htmlFor={`desktop-${policy.channel}-recommended`}>
                {t("platform:desktop.recommended")}
              </FieldLabel>
              <Input
                id={`desktop-${policy.channel}-recommended`}
                list={versions.length > 0 ? listId : undefined}
                aria-invalid={Boolean(errors.recommended_version)}
                value={recommended}
                onChange={(e) => {
                  const next = e.target.value;
                  setRecommended(next);
                  if (needsFilter) setFilterQuery(next);
                  revalidateIfSubmitted(next, minimum);
                }}
                onFocus={(e) => {
                  if (needsFilter) setFilterQuery(e.currentTarget.value);
                }}
                disabled={save.isPending}
                className="font-mono"
              />
              {errors.recommended_version ? (
                <FieldError>{errors.recommended_version}</FieldError>
              ) : null}
            </Field>
            <Field data-invalid={Boolean(errors.minimum_version)}>
              <FieldLabel htmlFor={`desktop-${policy.channel}-minimum`}>
                {t("platform:desktop.minimum")}
              </FieldLabel>
              <Input
                id={`desktop-${policy.channel}-minimum`}
                list={versions.length > 0 ? listId : undefined}
                aria-invalid={Boolean(errors.minimum_version)}
                value={minimum}
                onChange={(e) => {
                  const next = e.target.value;
                  setMinimum(next);
                  if (needsFilter) setFilterQuery(next);
                  revalidateIfSubmitted(recommended, next);
                }}
                onFocus={(e) => {
                  if (needsFilter) setFilterQuery(e.currentTarget.value);
                }}
                disabled={save.isPending}
                className="font-mono"
              />
              {errors.minimum_version ? <FieldError>{errors.minimum_version}</FieldError> : null}
            </Field>
            {versions.length > 0 ? (
              <datalist id={listId}>
                {suggestedVersions.map((v) => (
                  <option key={v} value={v} />
                ))}
              </datalist>
            ) : null}
            <Field>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor={`desktop-${policy.channel}-url`}>
                  {t("platform:desktop.updateUrl")}
                </FieldLabel>
                <HelpTip content={t("platform:desktop.updateUrlDescription")} />
              </div>
              <div className="flex items-center gap-2">
                <Input
                  id={`desktop-${policy.channel}-url`}
                  value={policy.update_url}
                  readOnly
                  className="font-mono"
                />
                <CopyButton value={policy.update_url} label={t("platform:desktop.updateUrl")} />
              </div>
            </Field>
          </FieldGroup>
        </CardContent>
        <CardFooter className="justify-end gap-2">
          {isDirty ? (
            <Button
              type="button"
              variant="outline"
              disabled={save.isPending}
              onClick={() => {
                setRecommended(policy.recommended_version);
                setMinimum(policy.minimum_version);
                setErrors({});
                setSubmitted(false);
                save.reset();
              }}
            >
              {t("platform:discard")}
            </Button>
          ) : null}
          <Button type="submit" disabled={!isDirty || save.isPending}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      </Card>
    </form>
  );
}
