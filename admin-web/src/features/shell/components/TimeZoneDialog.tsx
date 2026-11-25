import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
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
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useCurrentTenant, useMe } from "~/features/shell/context";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneLabel, useTimeZoneOptions } from "~/hooks/useTimeZoneLabel";
import { setCurrentTimeZone } from "~/lib/format";
import { getBrowserTimeZone, TIME_ZONES } from "~/lib/timezones";

const FOLLOW_DEFAULT = "__default__";

type TimeZoneDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

/** 个人时区优先于租户默认值；清除个人值后重新跟随租户或浏览器。 */
export function TimeZoneDialog({ open, onOpenChange }: TimeZoneDialogProps) {
  const { t } = useTranslation(["shell", "common"]);
  const me = useMe();
  const tenant = useCurrentTenant();
  const queryClient = useQueryClient();
  const current = me.user.timezone ?? FOLLOW_DEFAULT;
  const [zone, setZone] = useState(current);
  const browserZone = getBrowserTimeZone();
  const inheritedZone = tenant?.default_timezone ?? browserZone;
  const zoneLabel = useTimeZoneLabel();
  const inheritLabel = tenant
    ? t("shell:timeZone.followTenant", { timeZone: zoneLabel(inheritedZone) })
    : t("shell:timeZone.followBrowser", { timeZone: zoneLabel(inheritedZone) });
  const zones =
    TIME_ZONES.includes(zone) || zone === FOLLOW_DEFAULT ? TIME_ZONES : [zone, ...TIME_ZONES];
  const zoneOptions = useTimeZoneOptions(zones);
  const save = useApiMutation({
    mutationFn: () => api.me.update({ body: { timezone: zone === FOLLOW_DEFAULT ? "" : zone } }),
    success: t("shell:timeZone.saved"),
    onSuccess: (next) => {
      queryClient.setQueryData(meKeys.me(), next);
      setCurrentTimeZone(next.user.timezone, tenant?.default_timezone);
      onOpenChange(false);
    },
  });

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("shell:timeZone.title")}</DialogTitle>
          <DialogDescription>{t("shell:timeZone.description")}</DialogDescription>
        </DialogHeader>
        <Field>
          <FieldLabel>{t("shell:timeZone.field")}</FieldLabel>
          <OptionSelect
            label={t("shell:timeZone.field")}
            value={zone}
            options={[{ value: FOLLOW_DEFAULT, label: inheritLabel }, ...zoneOptions]}
            onChange={setZone}
          />
          <FieldDescription>{t("shell:timeZone.help")}</FieldDescription>
        </Field>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            {t("common:actions.cancel")}
          </Button>
          <Button disabled={zone === current || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
