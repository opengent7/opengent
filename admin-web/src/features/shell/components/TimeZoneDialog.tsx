import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { meKeys } from "~/features/auth/api";
import { getSessionEpoch } from "~/features/auth/session";
import { useCurrentTenant, useMe } from "~/features/shell/context";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useTimeZoneLabel, useTimeZoneOptions } from "~/hooks/useTimeZoneLabel";
import { setCurrentTimeZone } from "~/lib/format";
import { getBrowserTimeZone, getTimeZonesWithExtra } from "~/lib/timezones";

const FOLLOW_DEFAULT = "__default__";
const EMPTY_ZONES: readonly string[] = [];
const INITIAL_VISIBLE_ZONES = 60;
const INITIAL_EAGER_ZONES = 16;
const EAGER_HYDRATION_STEP_ZONES = 16;
const EAGER_HYDRATION_FALLBACK_MS = 16;

type TimeZoneDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

export function TimeZoneDialog({ open, onOpenChange }: TimeZoneDialogProps) {
  const { t } = useTranslation(["shell", "common"]);
  const me = useMe();
  const tenant = useCurrentTenant();
  const queryClient = useQueryClient();
  const current = me.user.timezone ?? FOLLOW_DEFAULT;
  const [zone, setZone] = useState(current);
  const [zoneSearch, setZoneSearch] = useState("");
  const [tzOpen, setTzOpen] = useState(false);
  const [visibleLimit, setVisibleLimit] = useState(INITIAL_VISIBLE_ZONES);
  const [hydratedLimit, setHydratedLimit] = useState(INITIAL_EAGER_ZONES);
  const zoneLabel = useTimeZoneLabel();
  const loadZones = open && tzOpen;

  useEffect(() => {
    if (!loadZones || visibleLimit <= INITIAL_VISIBLE_ZONES || hydratedLimit >= visibleLimit) {
      return;
    }
    const step = () => {
      setHydratedLimit((prev) => Math.min(visibleLimit, prev + EAGER_HYDRATION_STEP_ZONES));
    };
    if (typeof window !== "undefined" && typeof window.requestIdleCallback === "function") {
      const id = window.requestIdleCallback(step);
      return () => window.cancelIdleCallback(id);
    }
    const id = setTimeout(step, EAGER_HYDRATION_FALLBACK_MS);
    return () => clearTimeout(id);
  }, [loadZones, visibleLimit, hydratedLimit]);

  const needle = zoneSearch.trim().toLowerCase();
  const zones = loadZones
    ? getTimeZonesWithExtra(zone !== FOLLOW_DEFAULT ? zone : undefined)
    : EMPTY_ZONES;
  const effectiveEagerLimit =
    visibleLimit > INITIAL_VISIBLE_ZONES
      ? Math.min(visibleLimit, hydratedLimit)
      : INITIAL_EAGER_ZONES;
  const zoneOptions = useTimeZoneOptions(zones, {
    enabled: loadZones,
    eagerLimit: effectiveEagerLimit,
    selectedValue: zone !== FOLLOW_DEFAULT ? zone : undefined,
    search: zoneSearch,
  });
  const inheritedZone = open ? (tenant?.default_timezone ?? getBrowserTimeZone()) : "";
  const inheritLabel = !open
    ? ""
    : tenant
      ? t("shell:timeZone.followTenant", { timeZone: zoneLabel(inheritedZone) })
      : t("shell:timeZone.followBrowser", { timeZone: zoneLabel(inheritedZone) });
  const includeFollowDefault =
    loadZones &&
    (!needle || inheritLabel.toLowerCase().includes(needle) || FOLLOW_DEFAULT.includes(needle));
  const filteredOptions: SearchPickerOption[] = loadZones
    ? includeFollowDefault
      ? [{ value: FOLLOW_DEFAULT, label: inheritLabel }, ...zoneOptions]
      : zoneOptions
    : [];
  const selectedOption: SearchPickerOption | null = !open
    ? null
    : zone === FOLLOW_DEFAULT
      ? { value: FOLLOW_DEFAULT, label: inheritLabel }
      : { value: zone, label: zoneLabel(zone) };
  const save = useApiMutation({
    mutationFn: async () => {
      const epoch = getSessionEpoch();
      const next = await api.me.update({ body: { timezone: zone === FOLLOW_DEFAULT ? "" : zone } });
      return { next, epoch };
    },
    success: t("shell:timeZone.saved"),
    onSuccess: ({ next, epoch }) => {
      if (getSessionEpoch() !== epoch || next.user.id !== me.user.id) return;
      queryClient.setQueryData(meKeys.me(), next);
      setCurrentTimeZone(next.user.timezone, tenant?.default_timezone);
      onOpenChange(false);
    },
    toastError: false,
  });

  const closeClean = () => {
    save.reset();
    setZone(current);
    setZoneSearch("");
    setTzOpen(false);
    setVisibleLimit(INITIAL_VISIBLE_ZONES);
    setHydratedLimit(INITIAL_EAGER_ZONES);
    onOpenChange(false);
  };
  const guard = useDirtyGuard({
    dirty: zone !== current,
    blocked: save.isPending,
    onClose: closeClean,
  });

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => (next ? onOpenChange(true) : guard.onOpenChange(false))}
    >
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("shell:timeZone.title")}</DialogTitle>
          <DialogDescription>{t("shell:timeZone.description")}</DialogDescription>
        </DialogHeader>
        {save.error ? <ErrorAlert error={save.error} /> : null}
        <Field>
          <FieldLabel>{t("shell:timeZone.field")}</FieldLabel>
          <SearchPicker
            label={t("shell:timeZone.field")}
            placeholder={inheritLabel}
            searchPlaceholder={t("common:search.placeholderTimeZone")}
            value={selectedOption}
            options={filteredOptions}
            search={zoneSearch}
            onSearchChange={setZoneSearch}
            onChange={(o) => {
              setZoneSearch("");
              setZone(o.value);
            }}
            onOpenChange={(next) => {
              setTzOpen(next);
              if (!next) {
                setVisibleLimit(INITIAL_VISIBLE_ZONES);
                setHydratedLimit(INITIAL_EAGER_ZONES);
              }
            }}
            onVisibleLimitChange={(next) => {
              setVisibleLimit(next);
              if (next <= INITIAL_VISIBLE_ZONES) {
                setHydratedLimit(INITIAL_EAGER_ZONES);
              }
            }}
            emptyText={t("common:search.noTimeZones")}
          />
          <FieldDescription>{t("shell:timeZone.help")}</FieldDescription>
        </Field>
        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button disabled={zone === current || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
