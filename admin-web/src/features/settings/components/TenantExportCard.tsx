import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { exportTenantData } from "~/features/settings/api";
import { exportRangeSchema } from "~/features/settings/schema";
import { useApiMutation } from "~/hooks/useApiMutation";

type TenantExportCardProps = { tenant: string };

export function TenantExportCard({ tenant }: TenantExportCardProps) {
  const { t } = useTranslation("settings");
  const [range, setRange] = useState({ from: "", to: "" });
  const valid = exportRangeSchema.safeParse(range).success;
  const download = useApiMutation({ mutationFn: () => exportTenantData(tenant, range) });
  return (
    <Card className="max-w-2xl">
      <CardHeader>
        <CardTitle>{t("export.title")}</CardTitle>
        <CardDescription>{t("export.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <FieldDescription>{t("export.rangeHelp")}</FieldDescription>
          <div className="grid gap-3 sm:grid-cols-2">
            {(["from", "to"] as const).map((key) => (
              <Field key={key} data-invalid={!valid}>
                <FieldLabel htmlFor={`export-${key}`}>{t(`export.${key}`)}</FieldLabel>
                <Input
                  id={`export-${key}`}
                  type="date"
                  value={range[key]}
                  aria-invalid={!valid}
                  onChange={(e) => setRange({ ...range, [key]: e.target.value })}
                />
              </Field>
            ))}
          </div>
          {!valid ? <FieldError>{t("export.invalidRange")}</FieldError> : null}
          {download.error ? <ErrorAlert error={download.error} /> : null}
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button disabled={!valid || download.isPending} onClick={() => download.mutate()}>
          {download.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("export.download")}
        </Button>
      </CardFooter>
    </Card>
  );
}
