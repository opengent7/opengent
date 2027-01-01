import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { PlusIcon, ShieldAlertIcon, TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { getSessionEpoch } from "~/features/auth/session";
import { isBuiltinDriver } from "~/features/machines/api";
import {
  multiCloudRolloutQuery,
  platformKeys,
  sandboxDriverSettingsQuery,
} from "~/features/platform/api";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import {
  applyQuarantineEdits,
  isValidSandboxDriverKey,
  normalizeDriverList,
  sameDriverList,
} from "~/features/platform/multiCloud";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["SandboxDriverSettings"];

type QuarantineActionTarget = {
  driver: string;
  wantQuarantined: boolean;
  baseline: string[];
};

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
  const { t, i18n } = useTranslation(["platform", "machines", "settings"]);
  const extensions = (settings.extension_drivers ?? []).filter((d) => !isBuiltinDriver(d.key));
  const [hidden, setHidden] = useState<string[]>(settings.hidden_drivers);
  const [extensionHidden, setExtensionHidden] = useState<Record<string, boolean>>(() =>
    Object.fromEntries(extensions.map((driver) => [driver.key, driver.hidden])),
  );
  const [customDriver, setCustomDriver] = useState("");
  const [quarantineTarget, setQuarantineTarget] = useState<QuarantineActionTarget | null>(null);

  const serverQuarantined = normalizeDriverList(quarantinedDrivers ?? []);
  const registered = [
    ...new Set([...(settings.registered_drivers ?? []), ...extensions.map((driver) => driver.key)]),
  ];
  const allDrivers = [
    ...registered,
    ...serverQuarantined.filter((driver) => !registered.includes(driver)),
  ];

  const revisionValid = Number.isSafeInteger(settings.revision) && (settings.revision ?? -1) >= 0;
  const incompatible =
    settings.hidden_drivers.some((key) => !isBuiltinDriver(key)) ||
    (settings.revision !== undefined && !revisionValid);
  const dirty =
    [...hidden].sort().join(",") !== [...settings.hidden_drivers].sort().join(",") ||
    extensions.some((driver) => Boolean(extensionHidden[driver.key]) !== driver.hidden);

  const trimmedCustom = customDriver.trim();
  const customValid = trimmedCustom !== "" && isValidSandboxDriverKey(trimmedCustom);
  const customInvalid = trimmedCustom !== "" && !customValid;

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

  const openCustomQuarantine = () => {
    if (!customValid) return;
    setQuarantineTarget({
      driver: trimmedCustom,
      wantQuarantined: true,
      baseline: serverQuarantined,
    });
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
              {allDrivers.map((driver) => {
                const id = `sandbox-driver-${driver}`;
                const label = driverLabel(driver);
                const isRegistered = registered.includes(driver);
                const extension = extensions.find((item) => item.key === driver);
                const isHidden = extension
                  ? Boolean(extensionHidden[driver])
                  : hidden.includes(driver);
                const isQuarantined = serverQuarantined.includes(driver);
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
                                : setHidden(
                                    on ? hidden.filter((d) => d !== driver) : [...hidden, driver],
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
              })}
            </div>
          )}

          <p className="text-xs text-muted-foreground">{t("platform:sandboxDrivers.effect")}</p>

          {quarantineAvailable ? (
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
          ) : null}
        </FieldGroup>
      </SettingsCardForm>

      {quarantineTarget ? (
        <QuarantineDriverDialog
          target={quarantineTarget}
          driverDisplayName={driverLabel(quarantineTarget.driver)}
          onSaved={() => {
            if (quarantineTarget.driver === trimmedCustom) setCustomDriver("");
          }}
          onClose={() => setQuarantineTarget(null)}
        />
      ) : null}
    </>
  );
}

function QuarantineDriverDialog({
  target,
  driverDisplayName,
  onSaved,
  onClose,
}: {
  target: QuarantineActionTarget;
  driverDisplayName: string;
  onSaved: () => void;
  onClose: () => void;
}) {
  const { t } = useTranslation(["platform", "common"]);
  const queryClient = useQueryClient();
  const [reason, setReason] = useState("");
  const [reviewedBaseline, setReviewedBaseline] = useState(() =>
    normalizeDriverList(target.baseline),
  );
  const [externalConflict, setExternalConflict] = useState<"changed" | "alreadyApplied" | null>(
    null,
  );

  const edits: Readonly<Record<string, boolean>> = { [target.driver]: target.wantQuarantined };
  const trimmedReason = reason.trim();
  const normalizedNext = applyQuarantineEdits(reviewedBaseline, edits);
  const added = normalizedNext.filter((d) => !reviewedBaseline.includes(d));
  const removed = reviewedBaseline.filter((d) => !normalizedNext.includes(d));
  const hasEffectiveDiff = added.length > 0 || removed.length > 0;

  const mutation = useApiMutation({
    mutationFn: async () => {
      const epoch = getSessionEpoch();
      const latest = await api.platform.getMultiCloudRollout({});
      if (getSessionEpoch() !== epoch) return { status: "stale" as const };
      queryClient.setQueryData(platformKeys.multiCloudRollout(), latest);
      const latestDrivers = normalizeDriverList(latest.quarantined_drivers);
      if (!sameDriverList(latestDrivers, reviewedBaseline)) {
        return { status: "conflict" as const, latestDrivers };
      }
      const finalDrivers = applyQuarantineEdits(latestDrivers, edits);
      if (getSessionEpoch() !== epoch) return { status: "stale" as const };
      const updated = await api.platform.updateMultiCloudRollout({
        headers: { "Idempotency-Key": crypto.randomUUID() },
        body: { quarantined_drivers: finalDrivers, reason: trimmedReason },
      });
      if (getSessionEpoch() !== epoch) return { status: "stale" as const };
      queryClient.setQueryData(platformKeys.multiCloudRollout(), updated);
      return {
        status: "saved" as const,
        latestDrivers: normalizeDriverList(updated.quarantined_drivers),
      };
    },
    toastError: false,
    onSuccess: (res) => {
      if (res.status === "stale") return;
      if (res.status === "conflict") {
        setReviewedBaseline(res.latestDrivers);
        const rebased = applyQuarantineEdits(res.latestDrivers, edits);
        if (sameDriverList(rebased, res.latestDrivers)) {
          setExternalConflict("alreadyApplied");
          onSaved();
        } else {
          setExternalConflict("changed");
        }
        return;
      }
      toast.add({ type: "success", title: t("platform:multiCloud.quarantine.saved") });
      onSaved();
      onClose();
    },
  });

  const currentListLabel =
    reviewedBaseline.length > 0
      ? reviewedBaseline.join(", ")
      : t("platform:multiCloud.quarantine.noneLabel");

  return (
    <Dialog open onOpenChange={(open) => !open && !mutation.isPending && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {t(
              target.wantQuarantined
                ? "platform:sandboxDrivers.quarantineSingleTitle"
                : "platform:sandboxDrivers.unquarantineSingleTitle",
              { driver: driverDisplayName },
            )}
          </DialogTitle>
          <DialogDescription>
            {t(
              target.wantQuarantined
                ? "platform:sandboxDrivers.quarantineSingleDescription"
                : "platform:sandboxDrivers.unquarantineSingleDescription",
              { driver: driverDisplayName },
            )}
          </DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (trimmedReason && hasEffectiveDiff && !mutation.isPending) mutation.mutate();
          }}
        >
          <FieldGroup>
            {mutation.error ? <ErrorAlert error={mutation.error} /> : null}
            {externalConflict === "changed" ? (
              <Alert variant="destructive">
                <TriangleAlertIcon />
                <AlertTitle>{t("platform:multiCloud.quarantine.conflictTitle")}</AlertTitle>
                <AlertDescription>
                  {t("platform:multiCloud.quarantine.conflictDescription", {
                    current: currentListLabel,
                  })}
                </AlertDescription>
              </Alert>
            ) : null}
            {externalConflict === "alreadyApplied" ? (
              <Alert>
                <TriangleAlertIcon />
                <AlertTitle>{t("platform:multiCloud.quarantine.conflictTitle")}</AlertTitle>
                <AlertDescription>
                  {t("platform:multiCloud.quarantine.conflictNoDiff", {
                    current: currentListLabel,
                  })}
                </AlertDescription>
              </Alert>
            ) : null}
            {!hasEffectiveDiff ? (
              <p className="text-xs text-muted-foreground">
                {t("platform:multiCloud.quarantine.unchanged")}
              </p>
            ) : null}
            <Field>
              <FieldLabel htmlFor="quarantine-reason">
                {t("platform:multiCloud.reasonLabel")}
              </FieldLabel>
              <Textarea
                id="quarantine-reason"
                rows={3}
                maxLength={500}
                placeholder={t("platform:multiCloud.quarantine.reasonPlaceholder")}
                disabled={mutation.isPending || !hasEffectiveDiff}
                value={reason}
                onChange={(e) => setReason(e.target.value)}
              />
            </Field>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={mutation.isPending}
                onClick={onClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button
                type="submit"
                variant={added.length > 0 ? "destructive" : "default"}
                disabled={!trimmedReason || !hasEffectiveDiff || mutation.isPending}
              >
                {mutation.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t(
                  target.wantQuarantined
                    ? "platform:sandboxDrivers.quarantineAction"
                    : "platform:sandboxDrivers.unquarantineAction",
                )}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}
