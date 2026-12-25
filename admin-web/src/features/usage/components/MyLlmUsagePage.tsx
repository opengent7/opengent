import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { BarChart3Icon, ListIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { backoffPollInterval } from "~/api/polling";
import { DataTable } from "~/components/DataTable";
import { PageHeader } from "~/components/PageHeader";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useMe } from "~/features/shell/context";
import { myLlmUsageOverviewQuery, myLlmUsageRequestsQuery } from "~/features/usage/api";
import {
  HOURLY_MAX_DAYS,
  LlmOverviewSection,
  UsageRangeToolbar,
} from "~/features/usage/components/LlmOverviewSection";
import {
  type ActiveFilterChip,
  buildLlmRequestColumns,
  LlmRequestsToolbar,
} from "~/features/usage/components/llmRequestsShared";
import {
  defaultUsageRange,
  type LlmErrorClass,
  type LlmGranularity,
  type LlmRequestFilters,
  type LlmRequestStatus,
  type LlmUsageFilters,
  usageRangeDays,
  validUsageRange,
} from "~/features/usage/search";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

export type MyLlmUsageSearch = {
  tenant?: string;
  from?: string;
  to?: string;
  granularity?: LlmGranularity;
  model?: string;
  virtual_key?: string;
  status?: LlmRequestStatus;
  error_class?: LlmErrorClass;
  retried?: boolean;
  cursor?: string;
};

export function MyLlmUsagePage({ search }: { search: MyLlmUsageSearch }) {
  const { t, i18n } = useTranslation(["llmUsage", "status", "common"]);
  const locale = i18n.language;
  const me = useMe();
  const { timeZone } = useTimeZoneFormats();
  const navigate = useNavigate();
  const [autoRefresh, setAutoRefresh] = useState(false);

  const tenants = me.tenants.filter((m) => m.status === "active");
  const tenant =
    tenants.find((m) => m.slug === search.tenant)?.slug ??
    tenants.find((m) => m.id === me.last_tenant_id)?.slug ??
    tenants[0]?.slug;

  const defaults = defaultUsageRange(timeZone);
  const from = search.from ?? defaults.from;
  const to = search.to ?? defaults.to;
  const valid = validUsageRange(from, to);
  const daysSpan = valid ? usageRangeDays(from, to) : 0;
  const hourlyAllowed = valid && daysSpan <= HOURLY_MAX_DAYS;
  const effectiveGranularity: LlmGranularity =
    search.granularity === "hour" && hourlyAllowed ? "hour" : "day";

  const setSearch = (patch: Partial<MyLlmUsageSearch>) =>
    void navigate({
      to: ".",
      search: (prev) => ({ ...prev, cursor: undefined, ...patch }),
      replace: true,
    });

  const overviewFilters: LlmUsageFilters = {
    from,
    to,
    tz: timeZone,
    ...(effectiveGranularity === "hour" ? { granularity: "hour" } : {}),
  };
  const requestFilters: LlmRequestFilters = {
    from,
    to,
    tz: timeZone,
    ...(search.model ? { model: search.model } : {}),
    ...(search.virtual_key ? { virtual_key_id: search.virtual_key } : {}),
    ...(search.status ? { status: search.status } : {}),
    ...(search.error_class ? { error_class: search.error_class } : {}),
    ...(search.retried ? { retried_only: true } : {}),
  };

  const overview = useQuery({
    ...myLlmUsageOverviewQuery(me.user.id, tenant ?? "", overviewFilters),
    enabled: tenant !== undefined && valid,
  });
  const requests = useQuery({
    ...myLlmUsageRequestsQuery(me.user.id, tenant ?? "", requestFilters, search.cursor),
    enabled: tenant !== undefined && valid,
    refetchInterval: (q) => backoffPollInterval(autoRefresh ? 10_000 : false, q),
  });
  const pagination = useCursorPage(
    search.cursor,
    (cursor) =>
      void navigate({
        to: ".",
        search: (prev) => ({ ...prev, cursor }),
        replace: true,
      }),
    requests.data?.next_page_token,
    requests.isPlaceholderData,
    { list: "my_llm_requests", userId: me.user.id, tenant, ...requestFilters },
  );

  const columns = buildLlmRequestColumns({ t, locale, timeZone });
  const modelInput = useSyncedDebouncedFilter(search.model, (model) => setSearch({ model }));
  const hasRequestFilters = Boolean(
    search.model || search.virtual_key || search.status || search.error_class || search.retried,
  );
  const resetRequestFilters = () => {
    modelInput.clear();
    setSearch({
      model: undefined,
      virtual_key: undefined,
      status: undefined,
      error_class: undefined,
      retried: undefined,
    });
  };
  const activeChips: ActiveFilterChip[] = search.virtual_key
    ? [
        {
          key: "virtual_key",
          label: t("llmUsage:requests.diagnostics.virtualKey", { id: search.virtual_key }),
          onClear: () => setSearch({ virtual_key: undefined }),
        },
      ]
    : [];

  const toolbar = (
    <LlmRequestsToolbar
      modelInput={modelInput}
      status={search.status}
      errorClass={search.error_class}
      retried={search.retried}
      autoRefresh={autoRefresh}
      isFetching={requests.isFetching}
      onStatusChange={(status) => setSearch({ status })}
      onErrorClassChange={(error_class) => setSearch({ error_class })}
      onToggleRetried={() => setSearch({ retried: search.retried ? undefined : true })}
      onToggleAutoRefresh={() => setAutoRefresh((v) => !v)}
      chips={activeChips}
      hasFilters={hasRequestFilters}
      onReset={resetRequestFilters}
      note={
        search.virtual_key ? (
          <p className="w-full text-xs text-muted-foreground">
            {t("llmUsage:requests.diagnostics.virtualKeyTableOnlyNote")}
          </p>
        ) : null
      }
    />
  );

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("llmUsage:mine.title")} />
      <UsageRangeToolbar
        from={from}
        to={to}
        presetTz={timeZone}
        onRangeChange={setSearch}
        showGranularity
        effectiveGranularity={effectiveGranularity}
        hourlyAllowed={hourlyAllowed}
        onGranularityChange={(next) =>
          setSearch({ granularity: next === "day" ? undefined : "hour" })
        }
      />
      <FieldGroup className="grid gap-3 sm:grid-cols-3">
        {tenants.length > 1 ? (
          <Field>
            <FieldLabel>{t("llmUsage:filters.tenant")}</FieldLabel>
            <OptionSelect
              label={t("llmUsage:filters.tenant")}
              value={tenant}
              options={tenants.map((m) => ({ value: m.slug, label: m.name }))}
              onChange={(v) => setSearch({ tenant: v, virtual_key: undefined })}
            />
          </Field>
        ) : null}
        <Field data-invalid={!valid}>
          <FieldLabel htmlFor="my-llm-from">{t("llmUsage:filters.from")}</FieldLabel>
          <Input
            id="my-llm-from"
            type="date"
            value={from}
            aria-invalid={!valid}
            onChange={(e) => setSearch({ from: e.target.value })}
          />
        </Field>
        <Field data-invalid={!valid}>
          <FieldLabel htmlFor="my-llm-to">{t("llmUsage:filters.to")}</FieldLabel>
          <Input
            id="my-llm-to"
            type="date"
            value={to}
            aria-invalid={!valid}
            onChange={(e) => setSearch({ to: e.target.value })}
          />
        </Field>
      </FieldGroup>
      <p className="-mt-3 text-xs text-muted-foreground">
        {t("llmUsage:timezone", { tz: timeZone })}
      </p>
      {!valid ? <FieldError>{t("llmUsage:invalidRange")}</FieldError> : null}
      {valid && tenant ? (
        <>
          <LlmOverviewSection
            overview={overview.data}
            isPending={overview.isPending}
            error={overview.error}
            onRetry={() => void overview.refetch()}
            effectiveGranularity={effectiveGranularity}
            tz={timeZone}
            locale={locale}
            skeletonCount={4}
          />
          <DataTable
            columns={columns}
            data={requests.data?.items}
            isPending={requests.isPending}
            error={requests.error}
            onRetry={() => void requests.refetch()}
            getRowId={(row) => row.request_id}
            pagination={pagination}
            toolbar={toolbar}
            empty={{
              icon: ListIcon,
              title: t("llmUsage:requests.empty.title"),
              description: t("llmUsage:requests.empty.description"),
            }}
          />
        </>
      ) : !tenant ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <BarChart3Icon />
            </EmptyMedia>
            <EmptyTitle>{t("llmUsage:mine.noTenantTitle")}</EmptyTitle>
            <EmptyDescription>{t("llmUsage:mine.noTenantDescription")}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : null}
    </div>
  );
}
