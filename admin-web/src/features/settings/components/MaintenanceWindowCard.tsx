import type { components } from "@opengent/sdk";
import { zodResolver } from "@hookform/resolvers/zod";
import { useState } from "react";
import { useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import type { z } from "zod";

import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import {
  Field,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldSet,
  FieldLegend,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useSaveMaintenanceWindow } from "~/features/settings/api";
import { maintenanceWindowSchema } from "~/features/settings/schema";

type MaintenanceWindowCardProps = { tenant: components["schemas"]["Tenant"] };

export function MaintenanceWindowCard({ tenant }: MaintenanceWindowCardProps) {
  const { t } = useTranslation(["settings", "common"]);
  const [enabled, setEnabled] = useState(Boolean(tenant.maintenance_window));
  const form = useForm<z.infer<typeof maintenanceWindowSchema>>({
    resolver: zodResolver(maintenanceWindowSchema),
    mode: "onChange",
    defaultValues: tenant.maintenance_window ?? { days: [], start: "02:00", duration_minutes: 60 },
  });
  const save = useSaveMaintenanceWindow(tenant, t("settings:saved"));
  const days = useWatch({ control: form.control, name: "days" });
  const dirty = enabled !== Boolean(tenant.maintenance_window) || form.formState.isDirty;
  const submit = enabled
    ? form.handleSubmit((window) => save.mutate(window))
    : () => save.mutate(null);
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("settings:maintenance.title")}</CardTitle>
        <CardAction className="font-mono text-xs text-muted-foreground">
          {tenant.default_timezone}
        </CardAction>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <Field orientation="horizontal">
            <FieldLabel htmlFor="maintenance-enabled">
              {t("settings:maintenance.enabled")}
            </FieldLabel>
            <Switch id="maintenance-enabled" checked={enabled} onCheckedChange={setEnabled} />
          </Field>
          {enabled ? (
            <>
              <FieldSet>
                <FieldLegend>{t("settings:maintenance.days")}</FieldLegend>
                <ToggleGroup
                  multiple
                  variant="outline"
                  value={days.map(String)}
                  aria-label={t("settings:maintenance.days")}
                  onValueChange={(v) =>
                    form.setValue("days", v.map(Number), {
                      shouldDirty: true,
                      shouldValidate: true,
                    })
                  }
                >
                  {([0, 1, 2, 3, 4, 5, 6] as const).map((day) => (
                    <ToggleGroupItem key={day} value={String(day)}>
                      {t(`settings:maintenance.weekdays.${day}`)}
                    </ToggleGroupItem>
                  ))}
                </ToggleGroup>
                {form.formState.errors.days ? (
                  <FieldError>{t("settings:maintenance.invalidDays")}</FieldError>
                ) : null}
              </FieldSet>
              <Field data-invalid={Boolean(form.formState.errors.start)}>
                <FieldLabel htmlFor="maintenance-start">
                  {t("settings:maintenance.start")}
                </FieldLabel>
                <Input
                  id="maintenance-start"
                  type="time"
                  aria-invalid={Boolean(form.formState.errors.start)}
                  {...form.register("start")}
                />
                {form.formState.errors.start ? (
                  <FieldError>{t("settings:maintenance.invalidStart")}</FieldError>
                ) : null}
              </Field>
              <Field data-invalid={Boolean(form.formState.errors.duration_minutes)}>
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="maintenance-duration">
                    {t("settings:maintenance.duration")}
                  </FieldLabel>
                  <HelpTip content={t("settings:maintenance.durationHelp")} />
                </div>
                <Input
                  id="maintenance-duration"
                  type="number"
                  min={30}
                  max={720}
                  step={1}
                  aria-invalid={Boolean(form.formState.errors.duration_minutes)}
                  {...form.register("duration_minutes", { valueAsNumber: true })}
                />
                {form.formState.errors.duration_minutes ? (
                  <FieldError>{t("settings:maintenance.invalidDuration")}</FieldError>
                ) : null}
              </Field>
            </>
          ) : null}
          {save.error ? <ErrorAlert error={save.error} /> : null}
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={!dirty || save.isPending || (enabled && !form.formState.isValid)}
          onClick={() => void submit()}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
