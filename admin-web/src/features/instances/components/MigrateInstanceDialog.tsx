import type { components } from "@opengent/sdk";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { InfoIcon, TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { toast } from "~/components/ui/toast";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { instanceSnapshotsQuery } from "~/features/instances/api";
import { targetSandboxConfig } from "~/features/instances/compatibility";
import { invalidateInstanceViews } from "~/features/instances/useInstanceAction";
import { targetsQuery } from "~/features/machines/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Instance = components["schemas"]["Instance"];
type ActivationMode = NonNullable<
  components["schemas"]["MigrateInstanceTargetRequest"]["activation_mode"]
>;

const AUTO_SNAPSHOT = "__auto__";

type MigrateInstanceDialogProps = {
  tenant: string;
  instance: Instance;
  sourceTargetName?: string;
  onClose: () => void;
};

export function MigrateInstanceDialog({
  tenant,
  instance,
  sourceTargetName,
  onClose,
}: MigrateInstanceDialogProps) {
  const { t, i18n } = useTranslation(["instances", "machines", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const queryClient = useQueryClient();
  const router = useRouter();

  const targets = useQuery({
    ...targetsQuery(tenant, instance.project_id),
    retry: false,
  });
  const snapshots = useInfiniteQuery({
    ...instanceSnapshotsQuery(tenant, instance.id),
    retry: false,
  });

  const [destinationId, setDestinationId] = useState("");
  const [activationMode, setActivationMode] = useState<ActivationMode>("online");
  const [snapshotChoice, setSnapshotChoice] = useState<string>(AUTO_SNAPSHOT);
  const [authorizedSnapshotId, setAuthorizedSnapshotId] = useState<string | null>(null);

  const candidateTargets = targets.isSuccess
    ? (targets.data?.items ?? []).filter(
        (item) =>
          item.status === "ready" && item.role !== "builder" && item.id !== instance.target_id,
      )
    : [];
  const targetTypeLabel = (type: string) =>
    i18n.exists(`machines:types.${type}`) ? t(`machines:types.${type}` as never) : type;
  const isTrack2B = (target: components["schemas"]["Target"]) =>
    target.type === "sandbox" &&
    targetSandboxConfig(target)?.capabilities?.user_isolation === false;

  const selectableTargets = candidateTargets.filter((item) => !isTrack2B(item));
  const targetOptions = candidateTargets.map((item) => {
    const unsupported = isTrack2B(item);
    const typeLabel = targetTypeLabel(item.type);
    return {
      value: item.id,
      label: unsupported
        ? t("instances:migrate.targetUnsupportedOption", { name: item.name, type: typeLabel })
        : t("instances:targetSelect.option", { name: item.name, type: typeLabel }),
      disabled: unsupported,
    };
  });

  const availableSnapshots = snapshots.isSuccess
    ? (snapshots.data?.pages ?? [])
        .flatMap((page) => page.items)
        .filter((snap) => snap.status === "available")
    : [];

  const explicitSnapshot = snapshotChoice !== AUTO_SNAPSHOT;
  const selectedSnapshot = explicitSnapshot
    ? availableSnapshots.find((snap) => snap.id === snapshotChoice)
    : undefined;
  const snapshotUnavailable = explicitSnapshot && snapshots.isSuccess && !selectedSnapshot;
  const snapshotUnverified = explicitSnapshot && snapshots.isError;
  if (authorizedSnapshotId !== null && !snapshots.isPending && !selectedSnapshot) {
    setAuthorizedSnapshotId(null);
  }
  const allowPointInTime =
    explicitSnapshot && Boolean(selectedSnapshot) && authorizedSnapshotId === snapshotChoice;

  const snapshotOptions = [
    { value: AUTO_SNAPSHOT, label: t("instances:migrate.snapshotAuto") },
    ...availableSnapshots.map((snap) => ({
      value: snap.id,
      label: t("instances:migrate.snapshotOption", {
        id: snap.id,
        when: formatDateTime(snap.created_at),
      }),
    })),
    ...(snapshotUnavailable || snapshotUnverified
      ? [{ value: snapshotChoice, label: snapshotChoice, disabled: true }]
      : []),
  ];

  const selectedDest = targets.isSuccess
    ? selectableTargets.find((item) => item.id === destinationId)
    : undefined;
  const canSubmit =
    Boolean(selectedDest) && (!explicitSnapshot || (Boolean(selectedSnapshot) && allowPointInTime));

  const migrate = useApiMutation({
    mutationFn: () =>
      api.instances.migrateTarget({
        path: { instance: instance.id },
        headers: {
          "X-OpenGent-Tenant": tenant,
          "Idempotency-Key": crypto.randomUUID(),
        },
        body: {
          destination_target_id: destinationId,
          activation_mode: activationMode,
          ...(explicitSnapshot
            ? {
                source_snapshot_id: snapshotChoice,
                allow_point_in_time_snapshot: true,
              }
            : {}),
        },
      }),
    toastError: false,
    onSuccess: (res) => {
      void invalidateInstanceViews(queryClient, tenant, [instance.id]);
      toast.add({
        type: "success",
        title: t("instances:migrate.started", {
          name: instance.name,
          target: selectedDest?.name ?? res.destination_target_id,
        }),
        actionProps: {
          children: t("instances:operation.view"),
          onClick: () =>
            void router.navigate({
              to: "/t/$tenantSlug/operations/$operationId",
              params: { tenantSlug: tenant, operationId: res.operation_id },
            }),
        },
      });
      onClose();
    },
  });

  return (
    <Dialog open onOpenChange={(open) => !open && !migrate.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("instances:migrate.title")}</DialogTitle>
          <DialogDescription>
            {t("instances:migrate.description", {
              name: instance.name,
              source: sourceTargetName ?? instance.target_id ?? "—",
            })}
          </DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (canSubmit && !migrate.isPending) migrate.mutate();
          }}
        >
          <FieldGroup>
            {migrate.error ? <ErrorAlert error={migrate.error} /> : null}
            <Alert variant={explicitSnapshot ? "destructive" : "default"}>
              {explicitSnapshot ? <TriangleAlertIcon /> : <InfoIcon />}
              <AlertTitle>
                {explicitSnapshot
                  ? t("instances:migrate.pointInTimeTitle")
                  : t("instances:migrate.zeroLossTitle")}
              </AlertTitle>
              <AlertDescription>
                {explicitSnapshot
                  ? t("instances:migrate.pointInTimeDescription")
                  : t("instances:migrate.zeroLossDescription")}
              </AlertDescription>
            </Alert>
            <Field>
              <FieldLabel>{t("instances:migrate.destinationLabel")}</FieldLabel>
              {targets.isPending ? (
                <Skeleton className="h-9" />
              ) : targets.isError ? (
                <ErrorAlert error={targets.error} onRetry={() => void targets.refetch()} />
              ) : targetOptions.length === 0 ? (
                <FieldDescription>{t("instances:migrate.noDestinations")}</FieldDescription>
              ) : (
                <OptionSelect
                  label={t("instances:migrate.destinationLabel")}
                  placeholder={t("instances:migrate.destinationPlaceholder")}
                  value={destinationId || undefined}
                  disabled={migrate.isPending}
                  options={targetOptions}
                  onChange={setDestinationId}
                />
              )}
              <FieldDescription>{t("instances:migrate.destinationHelp")}</FieldDescription>
            </Field>
            <Field>
              <FieldLabel>{t("instances:migrate.activationModeLabel")}</FieldLabel>
              <OptionSelect
                label={t("instances:migrate.activationModeLabel")}
                value={activationMode}
                disabled={migrate.isPending}
                options={[
                  { value: "online", label: t("instances:migrate.modes.online") },
                  { value: "offline_park", label: t("instances:migrate.modes.offline_park") },
                ]}
                onChange={(v) => {
                  if (v === "online" || v === "offline_park") setActivationMode(v);
                }}
              />
              <FieldDescription>
                {t(`instances:migrate.modeDescriptions.${activationMode}`)}
              </FieldDescription>
            </Field>
            <Field data-invalid={snapshotUnavailable}>
              <FieldLabel>{t("instances:migrate.snapshotLabel")}</FieldLabel>
              {snapshots.isPending ? (
                <Skeleton className="h-9" />
              ) : (
                <OptionSelect
                  label={t("instances:migrate.snapshotLabel")}
                  value={snapshotChoice}
                  disabled={migrate.isPending}
                  options={snapshotOptions}
                  onChange={(next) => {
                    setSnapshotChoice(next);
                    setAuthorizedSnapshotId(null);
                  }}
                />
              )}
              {snapshots.isError ? (
                <div className="flex flex-col gap-1.5">
                  <ErrorAlert
                    error={snapshots.error}
                    title={t("instances:migrate.snapshotsLoadFailedTitle")}
                    onRetry={() =>
                      void (snapshots.isFetchNextPageError
                        ? snapshots.fetchNextPage()
                        : snapshots.refetch())
                    }
                  />
                  <FieldDescription>
                    {t("instances:migrate.snapshotsLoadFailedHint")}
                  </FieldDescription>
                </div>
              ) : null}
              {snapshots.hasNextPage ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="w-fit"
                  disabled={snapshots.isFetchingNextPage || migrate.isPending}
                  onClick={() => void snapshots.fetchNextPage()}
                >
                  {snapshots.isFetchingNextPage ? <Spinner data-icon="inline-start" /> : null}
                  {t("instances:migrate.loadMoreSnapshots")}
                </Button>
              ) : null}
              {snapshotUnavailable ? (
                <div role="alert" className="flex flex-col items-start gap-2">
                  <FieldError>{t("instances:migrate.snapshotUnavailable")}</FieldError>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => {
                      setSnapshotChoice(AUTO_SNAPSHOT);
                      setAuthorizedSnapshotId(null);
                    }}
                  >
                    {t("instances:migrate.snapshotAuto")}
                  </Button>
                </div>
              ) : null}
              <FieldDescription>{t("instances:migrate.snapshotHelp")}</FieldDescription>
            </Field>
            {explicitSnapshot && selectedSnapshot ? (
              <Field orientation="horizontal">
                <Switch
                  id="migrate-allow-pit-snapshot"
                  checked={allowPointInTime}
                  disabled={migrate.isPending}
                  onCheckedChange={(checked) =>
                    setAuthorizedSnapshotId(checked ? selectedSnapshot.id : null)
                  }
                />
                <div className="flex flex-col gap-0.5">
                  <FieldLabel htmlFor="migrate-allow-pit-snapshot">
                    {t("instances:migrate.allowPointInTimeLabel")}
                  </FieldLabel>
                  <FieldDescription>{t("instances:migrate.allowPointInTimeHelp")}</FieldDescription>
                </div>
              </Field>
            ) : null}
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={migrate.isPending}
                onClick={onClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button
                type="submit"
                variant={explicitSnapshot ? "destructive" : "default"}
                disabled={!canSubmit || migrate.isPending}
              >
                {migrate.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("instances:migrate.confirm")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}
