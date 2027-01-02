import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import {
  ChevronLeftIcon,
  ChevronRightIcon,
  PlusIcon,
  RotateCcwIcon,
  ShieldAlertIcon,
} from "~/components/icons";
import { memo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { AdvancedSection } from "~/components/AdvancedSection";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { isBuiltinDriver } from "~/features/machines/api";
import {
  multiCloudRolloutQuery,
  platformKeys,
  sandboxDriverSettingsQuery,
} from "~/features/platform/api";
import type { QuarantineActionTarget } from "~/features/platform/components/QuarantineDriverDialog";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import { isValidSandboxDriverKey, normalizeDriverList } from "~/features/platform/multiCloud";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { sameSet } from "~/lib/utils";

type Settings = components["schemas"]["SandboxDriverSettings"];

const DRIVER_PAGINATION_THRESHOLD = 40;
const DRIVERS_PER_PAGE = 20;

const loadQuarantineDriverDialog = () =>
  import("~/features/platform/components/QuarantineDriverDialog").then((m) => ({
    default: m.QuarantineDriverDialog,
  }));

export function SandboxDriverSettingsCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(sandboxDriverSettingsQuery());
  const rolloutQuery = useQuery({ ...multiCloudRolloutQuery(), retry: false });
  return (
    <QuerySettingsCard
      title={t("sandboxDrivers.title")}
      query={query}
      testId="sandbox-driver-settings-card"
    >
      {(settings) => (
        <SandboxDriverSettingsForm
          key={JSON.stringify(settings)}
          onReload={() => void query.refetch()}
          settings={settings}
          quarantinedDrivers={rolloutQuery.data?.quarantined_drivers}
          quarantineAvailable={rolloutQuery.isSuccess}
        />
      )}
    </QuerySettingsCard>
  );
}

type ManualQuarantineSectionProps = {
  clearedTarget: { driver: string; seq: number } | null;
  onQuarantineCustom: (driver: string) => void;
};

const ManualQuarantineSection = memo(function ManualQuarantineSection({
  clearedTarget,
  onQuarantineCustom,
}: ManualQuarantineSectionProps) {
  const { t } = useTranslation(["platform"]);
  const [customDriver, setCustomDriver] = useState("");
  const [lastSeenClearedSeq, setLastSeenClearedSeq] = useState(0);

  if (clearedTarget && clearedTarget.seq !== lastSeenClearedSeq) {
    setLastSeenClearedSeq(clearedTarget.seq);
    if (customDriver.trim() === clearedTarget.driver) {
      setCustomDriver("");
    }
  }

  const trimmedCustom = customDriver.trim();
  const customValid = trimmedCustom !== "" && isValidSandboxDriverKey(trimmedCustom);
  const customInvalid = trimmedCustom !== "" && !customValid;

  const openCustomQuarantine = () => {
    if (!customValid) return;
    onQuarantineCustom(trimmedCustom);
  };

  return (
    <AdvancedSection
      title={t("platform:sandboxDrivers.manualQuarantineTitle")}
      description={t("platform:sandboxDrivers.manualQuarantineDescription")}
      testId="sandbox-manual-quarantine"
    >
      <Field data-invalid={customInvalid}>
        <FieldLabel htmlFor="custom-quarantine-driver">
          {t("platform:multiCloud.quarantine.customLabel")}
        </FieldLabel>
        <div className="flex flex-wrap items-center gap-2">
          <Input
            id="custom-quarantine-driver"
            className="max-w-xs font-mono"
            maxLength={32}
            placeholder={t("platform:multiCloud.quarantine.customPlaceholder")}
            value={customDriver}
            onChange={(e) => setCustomDriver(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                openCustomQuarantine();
              }
            }}
          />
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={!customValid}
            onClick={openCustomQuarantine}
          >
            <PlusIcon data-icon="inline-start" />
            {t("platform:sandboxDrivers.quarantineAction")}
          </Button>
        </div>
        {customInvalid ? (
          <FieldError>{t("platform:multiCloud.quarantine.customInvalid")}</FieldError>
        ) : null}
      </Field>
    </AdvancedSection>
  );
});

type SandboxDriverSettingsFormProps = {
  settings: Settings;
  onReload?: () => void;
  quarantinedDrivers?: readonly string[];
  quarantineAvailable?: boolean;
};

export function SandboxDriverSettingsForm({
  settings,
  onReload,
  quarantinedDrivers,
  quarantineAvailable = false,
}: SandboxDriverSettingsFormProps) {
  const { t, i18n } = useTranslation(["platform", "machines", "settings", "common"]);
  const extensions = (settings.extension_drivers ?? []).filter((d) => !isBuiltinDriver(d.key));
  const [hidden, setHidden] = useState<string[]>(settings.hidden_drivers);
  const [extensionHidden, setExtensionHidden] = useState<Record<string, boolean>>(() =>
    Object.fromEntries(extensions.map((driver) => [driver.key, driver.hidden])),
  );
  const [quarantineTarget, setQuarantineTarget] = useState<QuarantineActionTarget | null>(null);
  const [clearedTarget, setClearedTarget] = useState<{ driver: string; seq: number } | null>(null);
  const searchInputRef = useRef<SearchInputHandle>(null);
  const [search, setSearch] = useState<string | undefined>();
  const [hasSearchText, setHasSearchText] = useState(false);
  const [page, setPage] = useState(0);

  const serverQuarantined = normalizeDriverList(quarantinedDrivers ?? []);
  const quarantinedSet = new Set(serverQuarantined);
  const hiddenSet = new Set(hidden);
  const extensionByKey = new Map(extensions.map((item) => [item.key, item]));
  const registeredSet = new Set([
    ...(settings.registered_drivers ?? []),
    ...extensions.map((driver) => driver.key),
  ]);
  const registered = Array.from(registeredSet);
  const allDrivers = [
    ...registered,
    ...serverQuarantined.filter((driver) => !registeredSet.has(driver)),
  ];

  const revisionValid = Number.isSafeInteger(settings.revision) && (settings.revision ?? -1) >= 0;
  const incompatible =
    settings.hidden_drivers.some((key) => !isBuiltinDriver(key)) ||
    (settings.revision !== undefined && !revisionValid);
  const dirty =
    !sameSet(hidden, settings.hidden_drivers) ||
    extensions.some((driver) => Boolean(extensionHidden[driver.key]) !== driver.hidden);

  const save = useApiMutation({
    mutationFn: () =>
      api.platform.updateSandboxDriverSettings({
        body: {
          hidden_drivers: hidden.filter(isBuiltinDriver),
          ...(settings.revision === undefined
            ? {}
            : {
                if_revision: settings.revision,
                extension_changes: Object.fromEntries(
                  extensions
                    .filter((driver) => Boolean(extensionHidden[driver.key]) !== driver.hidden)
                    .map((driver) => [driver.key, Boolean(extensionHidden[driver.key])]),
                ),
              }),
        },
      }),
    invalidate: [platformKeys.sandboxDriverSettings()],
    invalidateFilters: () => [
      {
        queryKey: tenantKeys.root,
        predicate: ({ queryKey }) =>
          queryKey[2] === "targets" &&
          (queryKey[3] === "sandbox-drivers" || queryKey[3] === "list" || queryKey[3] === "detail"),
      },
    ],
    success: t("settings:saved"),
    toastError: false,
  });

  const conflict = isApiError(save.error) && save.error.status === 409;
  const driverLabel = (driver: string) => {
    const key = `machines:sandbox.drivers.${driver}`;
    return i18n.exists(key) ? t(key as never) : driver;
  };

  const handleReset = () => {
    setHidden(settings.hidden_drivers);
    setExtensionHidden(Object.fromEntries(extensions.map((driver) => [driver.key, driver.hidden])));
    save.reset();
  };

  const handleQuarantineCustom = (driver: string) => {
    setQuarantineTarget({
      driver,
      wantQuarantined: true,
      baseline: serverQuarantined,
    });
  };

  const paginate = allDrivers.length > DRIVER_PAGINATION_THRESHOLD;
  const needle = (paginate ? (search ?? "") : "").trim().toLowerCase();
  const filteredDrivers = needle
    ? allDrivers.filter(
        (driver) =>
          driver.toLowerCase().includes(needle) ||
          driverLabel(driver).toLowerCase().includes(needle),
      )
    : allDrivers;
  const totalPages = Math.max(1, Math.ceil(filteredDrivers.length / DRIVERS_PER_PAGE));
  const safePage = paginate ? Math.min(page, totalPages - 1) : 0;
  const visibleDrivers = paginate
    ? filteredDrivers.slice(safePage * DRIVERS_PER_PAGE, (safePage + 1) * DRIVERS_PER_PAGE)
    : filteredDrivers;

  const resetSearch = () => {
    searchInputRef.current?.clear();
    setSearch(undefined);
    setPage(0);
  };

  return (
    <>
      <SettingsCardForm
        canSave={dirty && !conflict && !incompatible}
        canReset={dirty}
        error={conflict ? undefined : save.error}
        saving={save.isPending}
        onSave={() => save.mutate()}
        onReset={handleReset}
      >
        <FieldGroup>
          {conflict ? (
            <Alert variant="destructive">
              <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
                <span>{t("machines:sandbox.stale")}</span>
                <Button type="button" variant="outline" size="sm" onClick={onReload}>
                  {t("machines:sandbox.reload")}
                </Button>
              </AlertDescription>
            </Alert>
          ) : null}

          {allDrivers.length === 0 ? (
            <p className="text-sm text-muted-foreground">{t("platform:sandboxDrivers.empty")}</p>
          ) : (
            <div className="flex flex-col gap-2">
              {paginate ? (
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <DebouncedSearchInput
                      ref={searchInputRef}
                      className="w-64"
                      value={search}
                      onCommit={(next) => {
                        setSearch(next);
                        setPage(0);
                      }}
                      onHasTextChange={setHasSearchText}
                      placeholder={t("common:search.placeholderGeneric")}
                      aria-label={t("common:search.placeholderGeneric")}
                    />
                    {hasSearchText || needle ? (
                      <Button type="button" variant="ghost" size="sm" onClick={resetSearch}>
                        <RotateCcwIcon data-icon="inline-start" />
                        {t("common:actions.resetFilters")}
                      </Button>
                    ) : null}
                  </div>
                  <span className="text-xs text-muted-foreground tabular-nums">
                    {t("common:table.showingOf", {
                      shown: visibleDrivers.length,
                      total: filteredDrivers.length,
                    })}
                  </span>
                </div>
              ) : null}
              {visibleDrivers.length === 0 ? (
                <div className="flex flex-col items-center gap-2 rounded-lg border py-6 text-center text-xs text-muted-foreground">
                  <span>{t("common:table.noMatch")}</span>
                  <Button type="button" variant="outline" size="sm" onClick={resetSearch}>
                    {t("common:actions.resetFilters")}
                  </Button>
                </div>
              ) : (
                visibleDrivers.map((driver) => {
                  const id = `sandbox-driver-${driver}`;
                  const label = driverLabel(driver);
                  const isRegistered = registeredSet.has(driver);
                  const extension = extensionByKey.get(driver);
                  const isHidden = extension
                    ? Boolean(extensionHidden[driver])
                    : hiddenSet.has(driver);
                  const isQuarantined = quarantinedSet.has(driver);
                  const unavailable =
                    incompatible ||
                    (!isBuiltinDriver(driver) && (!extension?.registered || !revisionValid));

                  return (
                    <div
                      key={driver}
                      data-testid={`sandbox-driver-row-${driver}`}
                      className="flex flex-wrap items-center justify-between gap-3 rounded-lg bg-muted/30 px-3.5 py-2.5"
                    >
                      <div className="flex flex-wrap items-center gap-2">
                        {isRegistered ? (
                          <FieldLabel htmlFor={id} className="text-sm font-medium">
                            {label}
                          </FieldLabel>
                        ) : (
                          <span className="text-sm font-medium">{label}</span>
                        )}
                        {label !== driver ? (
                          <span className="font-mono text-xs text-muted-foreground">{driver}</span>
                        ) : null}
                        {isQuarantined ? (
                          <Badge variant="ghost" className="bg-error/10 text-error-foreground">
                            {t("platform:multiCloud.quarantine.quarantinedTag")}
                          </Badge>
                        ) : isRegistered && isHidden ? (
                          <Badge variant="outline">
                            {t("platform:sandboxDrivers.newConnectionsPaused")}
                          </Badge>
                        ) : null}
                        {isRegistered && unavailable ? (
                          <span className="text-xs text-muted-foreground">
                            {t(
                              extension?.registered === false
                                ? "machines:sandbox.unregistered"
                                : "machines:sandbox.unsupported",
                            )}
                          </span>
                        ) : null}
                      </div>
                      <div className="flex flex-wrap items-center gap-3">
                        {isRegistered ? (
                          <div className="flex items-center gap-2">
                            <span className="text-xs text-muted-foreground">
                              {t("platform:sandboxDrivers.allowNewConnections")}
                            </span>
                            <Switch
                              id={id}
                              checked={!isHidden}
                              disabled={conflict || unavailable || save.isPending}
                              onCheckedChange={(on) =>
                                extension
                                  ? setExtensionHidden((prev) => ({ ...prev, [driver]: !on }))
                                  : setHidden((prev) =>
                                      on ? prev.filter((d) => d !== driver) : [...prev, driver],
                                    )
                              }
                            />
                          </div>
                        ) : null}
                        {quarantineAvailable ? (
                          <Button
                            type="button"
                            size="xs"
                            variant={isQuarantined ? "outline" : "destructive-outline"}
                            onClick={() =>
                              setQuarantineTarget({
                                driver,
                                wantQuarantined: !isQuarantined,
                                baseline: serverQuarantined,
                              })
                            }
                          >
                            <ShieldAlertIcon data-icon="inline-start" />
                            {t(
                              isQuarantined
                                ? "platform:sandboxDrivers.unquarantineAction"
                                : "platform:sandboxDrivers.quarantineAction",
                            )}
                          </Button>
                        ) : null}
                      </div>
                    </div>
                  );
                })
              )}
              {paginate && totalPages > 1 ? (
                <div className="flex items-center justify-end gap-2 pt-1">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={safePage <= 0}
                    onClick={() => setPage(Math.max(0, safePage - 1))}
                  >
                    <ChevronLeftIcon data-icon="inline-start" />
                    {t("common:table.prev")}
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={safePage >= totalPages - 1}
                    onClick={() => setPage(Math.min(totalPages - 1, safePage + 1))}
                  >
                    {t("common:table.next")}
                    <ChevronRightIcon data-icon="inline-end" />
                  </Button>
                </div>
              ) : null}
            </div>
          )}

          <p className="text-xs text-muted-foreground">{t("platform:sandboxDrivers.effect")}</p>

          {quarantineAvailable ? (
            <ManualQuarantineSection
              clearedTarget={clearedTarget}
              onQuarantineCustom={handleQuarantineCustom}
            />
          ) : null}
        </FieldGroup>
      </SettingsCardForm>

      {quarantineTarget ? (
        <LazyDeferredDialog
          load={loadQuarantineDriverDialog}
          onClose={() => setQuarantineTarget(null)}
          componentProps={{
            target: quarantineTarget,
            driverDisplayName: driverLabel(quarantineTarget.driver),
            onSaved: () =>
              setClearedTarget((prev) => ({
                driver: quarantineTarget.driver,
                seq: (prev?.seq ?? 0) + 1,
              })),
            onClose: () => setQuarantineTarget(null),
          }}
        />
      ) : null}
    </>
  );
}
