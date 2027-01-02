import type { ColumnDef } from "@tanstack/react-table";
import { useQuery, type UseQueryResult } from "@tanstack/react-query";
import { KeyRoundIcon, TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { SettingsCardForm } from "~/features/platform/components/SettingsCardForm";
import {
  expiresSoon,
  PLATFORM_ENTRY_CHOOSERS,
  RELAY_CERT_RENEWALS,
  type RelayCertRenewal,
  relayKeys,
  relayRenewalsQuery,
  type RelaySettings,
  relaySettingsQuery,
} from "~/features/platform/relay";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type RenewalsPageData = {
  items: RelayCertRenewal[];
  next_page_token?: string;
};

export function RelaySettingsSection() {
  const query = useQuery(relaySettingsQuery());
  const [openOnly, setOpenOnly] = useState(false);
  const [cursor, setCursor] = useState<string | undefined>();
  const shouldLoadRenewals = Boolean(
    query.data && (query.data.relay_available || query.data.cert_renewal === "manual"),
  );
  const renewals = useQuery({
    ...relayRenewalsQuery(openOnly || undefined, cursor),
    enabled: shouldLoadRenewals,
  });
  if (query.isPending) return <Skeleton className="h-24" />;
  if (query.isError) return <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />;
  const hasOpenRenewals = (renewals.data?.items ?? []).some((r) => r.status === "pending");
  const settingsKey = `${query.data.platform_entry_chooser}:${query.data.cert_renewal}:${query.data.relay_available}`;
  return (
    <>
      <RelaySettingsCard
        key={settingsKey}
        settings={query.data}
        hasOpenRenewals={hasOpenRenewals}
      />
      {shouldLoadRenewals ? (
        <RelayRenewalsCard
          manual={query.data.cert_renewal === "manual"}
          query={renewals}
          openOnly={openOnly}
          onOpenOnlyChange={setOpenOnly}
          cursor={cursor}
          onCursorChange={setCursor}
        />
      ) : null}
    </>
  );
}

type RelaySettingsCardProps = {
  settings: RelaySettings;
  hasOpenRenewals: boolean;
};

function RelaySettingsCard({ settings, hasOpenRenewals }: RelaySettingsCardProps) {
  const { t } = useTranslation(["platform", "settings"]);
  const [expanded, setExpanded] = useState(settings.relay_available);
  const [chooser, setChooser] = useState(settings.platform_entry_chooser);
  const [renewal, setRenewal] = useState(settings.cert_renewal);
  const dirty = chooser !== settings.platform_entry_chooser || renewal !== settings.cert_renewal;
  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateRelaySettings({
        body: { platform_entry_chooser: chooser, cert_renewal: renewal },
      }),
    invalidate: [relayKeys.all],
    success: t("settings:saved"),
    toastError: false,
  });

  const handleReset = () => {
    setChooser(settings.platform_entry_chooser);
    setRenewal(settings.cert_renewal);
    save.reset();
  };

  if (!settings.relay_available && !expanded) {
    return (
      <Card data-testid="relay-settings-collapsed">
        <CardHeader>
          <CardTitle className="flex flex-wrap items-center gap-2">
            <span>{t("platform:relay.title")}</span>
            <Badge variant="outline">{t("platform:relay.notConfiguredBadge")}</Badge>
          </CardTitle>
          <CardDescription>{t("platform:relay.notConfigured")}</CardDescription>
          <CardAction>
            <Button type="button" size="sm" variant="outline" onClick={() => setExpanded(true)}>
              {t("platform:relay.preconfigure")}
            </Button>
          </CardAction>
        </CardHeader>
      </Card>
    );
  }

  return (
    <SettingsCardForm
      title={
        <span className="flex flex-wrap items-center gap-2">
          <span>{t("platform:relay.title")}</span>
          {!settings.relay_available ? (
            <Badge variant="outline">{t("platform:relay.notConfiguredBadge")}</Badge>
          ) : null}
        </span>
      }
      action={
        !settings.relay_available ? (
          <Button type="button" size="sm" variant="ghost" onClick={() => setExpanded(false)}>
            {t("platform:relay.collapse")}
          </Button>
        ) : undefined
      }
      canSave={dirty}
      canReset={dirty}
      saving={save.isPending}
      error={save.error}
      onSave={() => save.mutate()}
      onReset={handleReset}
    >
      {!settings.relay_available ? (
        <Alert>
          <TriangleAlertIcon />
          <AlertDescription>{t("platform:relay.notConfigured")}</AlertDescription>
        </Alert>
      ) : null}
      <FieldGroup>
        <Field>
          <FieldLabel>{t("platform:relay.chooser")}</FieldLabel>
          <OptionSelect
            label={t("platform:relay.chooser")}
            className="w-full sm:w-80"
            value={chooser}
            disabled={save.isPending}
            options={PLATFORM_ENTRY_CHOOSERS.map((v) => ({
              value: v,
              label: t(`platform:relay.choosers.${v}`),
            }))}
            onChange={(v) => setChooser(v as RelaySettings["platform_entry_chooser"])}
          />
          <FieldDescription>{t(`platform:relay.chooserHelp.${chooser}`)}</FieldDescription>
        </Field>
        <AdvancedSection
          title={t("platform:relay.renewalAdvancedTitle")}
          defaultOpen={settings.cert_renewal === "manual" || hasOpenRenewals}
          forceOpen={renewal === "manual" || hasOpenRenewals}
          testId="relay-renewal-advanced"
        >
          <Field>
            <FieldLabel>{t("platform:relay.renewal")}</FieldLabel>
            <OptionSelect
              label={t("platform:relay.renewal")}
              className="w-full sm:w-80"
              value={renewal}
              disabled={save.isPending}
              options={RELAY_CERT_RENEWALS.map((v) => ({
                value: v,
                label: t(`platform:relay.renewals.${v}`),
              }))}
              onChange={(v) => setRenewal(v as RelaySettings["cert_renewal"])}
            />
            <FieldDescription>{t(`platform:relay.renewalHelp.${renewal}`)}</FieldDescription>
          </Field>
        </AdvancedSection>
      </FieldGroup>
    </SettingsCardForm>
  );
}

type RelayRenewalsCardProps = {
  manual: boolean;
  query: UseQueryResult<RenewalsPageData>;
  openOnly: boolean;
  onOpenOnlyChange: (openOnly: boolean) => void;
  cursor: string | undefined;
  onCursorChange: (cursor: string | undefined) => void;
};

function RelayRenewalsCard({
  manual,
  query,
  openOnly,
  onOpenOnlyChange,
  cursor,
  onCursorChange,
}: RelayRenewalsCardProps) {
  const { t } = useTranslation(["platform", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const pagination = useCursorPage(
    cursor,
    onCursorChange,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "relay_cert_renewals", openOnly },
  );
  const [deciding, setDeciding] = useState<{ renewal: RelayCertRenewal; approve: boolean } | null>(
    null,
  );
  const decide = useApiMutation({
    mutationFn: ({ renewal, approve }: { renewal: RelayCertRenewal; approve: boolean }) =>
      approve
        ? api.platform.approveRelayCertRenewal({ path: { renewal: renewal.id } })
        : api.platform.rejectRelayCertRenewal({ path: { renewal: renewal.id } }),
    invalidate: [relayKeys.renewals()],
    success: t("platform:relay.decided"),
    toastError: false,
  });
  const items = query.data?.items;
  const urgent = (items ?? []).some(
    (r) => r.status === "pending" && expiresSoon(r.current_not_after),
  );
  if (!manual && !openOnly && !cursor && (items?.length ?? 0) === 0 && !query.isError) return null;
  const columns: ColumnDef<RelayCertRenewal>[] = [
    {
      id: "relay",
      header: t("platform:relay.relayName"),
      cell: ({ row }) => <span className="font-mono">{row.original.relay_name}</span>,
    },
    {
      id: "status",
      header: t("platform:relay.status"),
      cell: ({ row }) => <StatusBadge kind="relayRenewal" status={row.original.status} />,
    },
    {
      id: "expires",
      header: t("platform:relay.currentNotAfter"),
      cell: ({ row }) => {
        const r = row.original;
        if (!r.current_not_after) return "—";
        return (
          <span className="flex items-center gap-2 tabular-nums">
            {formatDateTime(r.current_not_after)}
            {r.status === "pending" && expiresSoon(r.current_not_after) ? (
              <Badge variant="destructive">{t("platform:relay.expiresSoon")}</Badge>
            ) : null}
          </span>
        );
      },
    },
    {
      id: "requests",
      header: t("platform:relay.requests"),
      cell: ({ row }) => (
        <span className="tabular-nums">
          {t("platform:relay.requestCount", {
            count: row.original.request_count,
            at: formatDateTime(row.original.last_requested_at),
          })}
        </span>
      ),
    },
    {
      id: "actions",
      header: t("common:table.actions"),
      cell: ({ row }) =>
        row.original.status === "pending" ? (
          <div className="flex gap-2">
            <Button
              size="sm"
              variant="outline"
              onClick={() => {
                decide.reset();
                setDeciding({ renewal: row.original, approve: true });
              }}
            >
              {t("platform:relay.approve")}
            </Button>
            <Button
              size="sm"
              variant="ghost"
              onClick={() => {
                decide.reset();
                setDeciding({ renewal: row.original, approve: false });
              }}
            >
              {t("platform:relay.reject")}
            </Button>
          </div>
        ) : null,
    },
  ];
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("platform:relay.renewalsTitle")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {urgent ? (
          <Alert variant="destructive">
            <TriangleAlertIcon />
            <AlertDescription>{t("platform:relay.urgent")}</AlertDescription>
          </Alert>
        ) : null}
        <DataTable
          columns={columns}
          data={items}
          isPending={query.isPending}
          isRefreshing={query.isFetching && query.isPlaceholderData}
          error={query.error}
          onRetry={() => void query.refetch()}
          getRowId={(r) => r.id}
          pagination={pagination}
          toolbar={
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("platform:relay.status")}
              value={[openOnly ? "open" : "all"]}
              onValueChange={(v) => {
                const next = v[0];
                if (next === "open" || next === "all") {
                  onOpenOnlyChange(next === "open");
                  onCursorChange(undefined);
                }
              }}
            >
              <ToggleGroupItem value="all">{t("platform:relay.allRenewals")}</ToggleGroupItem>
              <ToggleGroupItem value="open">{t("platform:relay.openOnly")}</ToggleGroupItem>
            </ToggleGroup>
          }
          empty={{
            icon: KeyRoundIcon,
            title: t(
              openOnly ? "platform:relay.renewalsEmptyOpen" : "platform:relay.renewalsEmpty",
            ),
          }}
        />
      </CardContent>
      {deciding ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open) {
              setDeciding(null);
              decide.reset();
            }
          }}
          title={t(deciding.approve ? "platform:relay.approve" : "platform:relay.reject")}
          description={t(
            deciding.approve ? "platform:relay.approveHelp" : "platform:relay.rejectHelp",
            {
              relay: deciding.renewal.relay_name,
            },
          )}
          error={decide.error ? <ErrorAlert error={decide.error} /> : null}
          confirmLabel={t(deciding.approve ? "platform:relay.approve" : "platform:relay.reject")}
          destructive={!deciding.approve}
          onConfirm={() => decide.mutateAsync(deciding)}
        />
      ) : null}
    </Card>
  );
}
