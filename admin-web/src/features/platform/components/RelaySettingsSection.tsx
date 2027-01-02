import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { SettingsCardForm } from "~/features/platform/components/SettingsCardForm";
import {
  PLATFORM_ENTRY_CHOOSERS,
  RELAY_CERT_RENEWALS,
  relayKeys,
  relayRenewalsQuery,
  type RelaySettings,
  relaySettingsQuery,
} from "~/features/platform/relay";
import { useApiMutation } from "~/hooks/useApiMutation";

const loadRelayRenewalsCard = () =>
  import("~/features/platform/components/RelayRenewalsCard").then((m) => ({
    default: m.RelayRenewalsCard,
  }));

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
        <LazyPanelBoundary
          load={loadRelayRenewalsCard}
          fallback={null}
          componentProps={{
            manual: query.data.cert_renewal === "manual",
            query: renewals,
            openOnly,
            onOpenOnlyChange: setOpenOnly,
            cursor,
            onCursorChange: setCursor,
          }}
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
