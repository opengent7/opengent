import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { getSessionEpoch } from "~/features/auth/session";
import { exportTenantData, type TenantExportResult } from "~/features/settings/api";
import { exportRangeSchema } from "~/features/settings/schema";
import { saveDownload } from "~/features/usage/download";
import { useApiMutation } from "~/hooks/useApiMutation";

type TenantExportCardProps = { tenant: string };
type ExportRangeMode = "default" | "custom";
type ExportVars = {
  tenant: string;
  range: { from: string; to: string };
};
type ExportOutcome = TenantExportResult & {
  tenant: string;
  requestId: number;
  signal: AbortSignal;
  sessionEpoch: number;
};

export function TenantExportCard({ tenant }: TenantExportCardProps) {
  const { t } = useTranslation("settings");
  const [mode, setMode] = useState<ExportRangeMode>("default");
  const [range, setRange] = useState({ from: "", to: "" });
  const customFilled = range.from !== "" && range.to !== "";
  const valid = mode === "default" || (customFilled && exportRangeSchema.safeParse(range).success);
  const showCustomError = mode === "custom" && (range.from !== "" || range.to !== "") && !valid;

  const activeTenantRef = useRef<string | null>(tenant);
  const prevTenantRef = useRef(tenant);
  const latestRequestIdRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  const download = useApiMutation<ExportVars, ExportOutcome>({
    mutationFn: ({ tenant: originTenant, range: exportRange }) => {
      abortRef.current?.abort();
      const ac = new AbortController();
      abortRef.current = ac;
      const requestId = latestRequestIdRef.current + 1;
      latestRequestIdRef.current = requestId;
      const sessionEpoch = getSessionEpoch();
      return exportTenantData(originTenant, exportRange, ac.signal)
        .then((result) => ({
          ...result,
          tenant: originTenant,
          requestId,
          signal: ac.signal,
          sessionEpoch,
        }))
        .finally(() => {
          if (abortRef.current === ac) {
            abortRef.current = null;
          }
        });
    },
    onSuccess: ({ blob, filename, tenant: originTenant, requestId, signal, sessionEpoch }) => {
      if (
        signal.aborted ||
        activeTenantRef.current !== originTenant ||
        latestRequestIdRef.current !== requestId ||
        getSessionEpoch() !== sessionEpoch
      ) {
        return;
      }
      saveDownload(blob, filename);
    },
    toastError: false,
  });

  const { reset: resetDownload } = download;

  useEffect(() => {
    activeTenantRef.current = tenant;
    if (prevTenantRef.current !== tenant) {
      prevTenantRef.current = tenant;
      resetDownload();
    }
    return () => {
      activeTenantRef.current = null;
      latestRequestIdRef.current += 1;
      abortRef.current?.abort();
      abortRef.current = null;
    };
  }, [tenant, resetDownload]);

  return (
    <Card>
      <CardHeader>
        <div className="flex items-center gap-1.5">
          <CardTitle>{t("export.title")}</CardTitle>
          <HelpTip content={t("export.rangeHelp")} />
        </div>
        <CardDescription>{t("export.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <Field>
            <FieldLabel>{t("export.rangeModeLabel")}</FieldLabel>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("export.rangeModeLabel")}
              value={[mode]}
              onValueChange={(v) => {
                const next = v[0] as ExportRangeMode | undefined;
                if (next) setMode(next);
              }}
            >
              <ToggleGroupItem value="default">{t("export.modeDefault")}</ToggleGroupItem>
              <ToggleGroupItem value="custom">{t("export.modeCustom")}</ToggleGroupItem>
            </ToggleGroup>
          </Field>
          {mode === "custom" ? (
            <>
              <div className="grid gap-3 sm:grid-cols-2">
                {(["from", "to"] as const).map((key) => (
                  <Field key={key} data-invalid={showCustomError || undefined}>
                    <FieldLabel htmlFor={`export-${key}`}>{t(`export.${key}`)}</FieldLabel>
                    <Input
                      id={`export-${key}`}
                      type="date"
                      value={range[key]}
                      aria-invalid={showCustomError || undefined}
                      onChange={(e) => setRange({ ...range, [key]: e.target.value })}
                    />
                  </Field>
                ))}
              </div>
              {showCustomError ? <FieldError>{t("export.invalidRange")}</FieldError> : null}
            </>
          ) : null}
          {download.error ? <ErrorAlert error={download.error} /> : null}
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={!valid || download.isPending}
          onClick={() =>
            download.mutate({
              tenant,
              range: mode === "custom" ? range : { from: "", to: "" },
            })
          }
        >
          {download.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("export.download")}
        </Button>
      </CardFooter>
    </Card>
  );
}
