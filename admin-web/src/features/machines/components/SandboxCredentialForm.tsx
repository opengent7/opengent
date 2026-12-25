import {
  isStaleSandboxRevision,
  type SandboxRevision,
} from "~/features/machines/sandboxCapabilities";
import type { components } from "@opengent/sdk";
import { CheckIcon, CircleAlertIcon, TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { machineKeys } from "~/features/machines/api";
import { strictCheckReason } from "~/features/machines/components/SandboxTargetSettingsEditor";
import { useApiMutation } from "~/hooks/useApiMutation";

type Credential = components["schemas"]["SandboxCredential"];
type Check = components["schemas"]["SandboxCheck"];

type SandboxCredentialFormProps = {
  tenant: string;
  revision?: SandboxRevision;
  targetId: string;
  onSaved?: (c: Credential) => void;
  onCancel?: () => void;
};

export function SandboxCredentialForm({
  tenant,
  targetId,
  revision,
  onSaved,
  onCancel,
}: SandboxCredentialFormProps) {
  const { t } = useTranslation(["machines", "common"]);
  const [apiKey, setApiKey] = useState("");
  const [error, setError] = useState<unknown>(null);
  const [result, setResult] = useState<Credential | null>(null);
  const rejected = rejectedCheck(error);
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.setSandboxCredential({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { target: targetId },
        body: { ...revision, api_key: apiKey.trim() },
      }),
    invalidate: [machineKeys.target(tenant, targetId), machineKeys.targets(tenant)],
    onSuccess: (c) => {
      setResult(c);
      setApiKey("");
      onSaved?.(c);
    },
    toastError: false,
  });
  return (
    <FieldGroup>
      <Field>
        <FieldLabel htmlFor="sandbox-api-key">{t("machines:sandbox.apiKey")}</FieldLabel>
        <Input
          id="sandbox-api-key"
          type="password"
          autoComplete="off"
          disabled={save.isPending}
          value={apiKey}
          onChange={(e) => setApiKey(e.target.value)}
        />
        <FieldDescription>{t("machines:sandbox.apiKeyHelp")}</FieldDescription>
      </Field>
      {rejected ? (
        <>
          <Alert variant="destructive">
            <CircleAlertIcon />
            <AlertTitle>{t("machines:sandbox.rotationRejected")}</AlertTitle>
          </Alert>
          <SandboxCheckResult check={rejected} />
        </>
      ) : error ? (
        <ErrorAlert
          error={error}
          message={isStaleSandboxRevision(error) ? t("machines:sandbox.stale") : undefined}
        />
      ) : null}
      <div className="flex items-center gap-2">
        <Button
          disabled={apiKey.trim() === "" || save.isPending || isStaleSandboxRevision(error)}
          onClick={() => {
            setError(null);
            save.mutate(undefined, { onError: setError });
          }}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("machines:sandbox.saveAndCheck")}
        </Button>
        {onCancel ? (
          <Button type="button" variant="outline" disabled={save.isPending} onClick={onCancel}>
            {t("common:actions.cancel")}
          </Button>
        ) : null}
      </div>
      {result ? <SandboxCheckResult check={result.check} /> : null}
    </FieldGroup>
  );
}

export function extractSandboxCheckError(err: unknown): Check | null {
  if (!isApiError(err, "INVALID_ARGUMENT")) return null;
  const details = err.details as { field?: string; check?: Check } | undefined;
  if (!details?.check) return null;
  return details.field === "sandbox_credential" || details.field === "api_key"
    ? details.check
    : null;
}

function rejectedCheck(err: unknown): Check | null {
  if (!isApiError(err, "INVALID_ARGUMENT")) return null;
  const details = err.details as { field?: string; check?: Check } | undefined;
  return details?.field === "api_key" && details.check ? details.check : null;
}

type SandboxCheckResultProps = {
  check: Check;
  selfHostedTrafficNote?: boolean;
  onSwitchToRelay?: () => void;
};

export function SandboxCheckResult({
  check,
  selfHostedTrafficNote = false,
  onSwitchToRelay,
}: SandboxCheckResultProps) {
  const { t } = useTranslation("machines");
  if (check.ok) {
    return (
      <>
        <Alert>
          <CheckIcon />
          <AlertTitle>
            {t(selfHostedTrafficNote ? "sandbox.checkApiOk" : "sandbox.checkOk")}
          </AlertTitle>
          {selfHostedTrafficNote ? (
            <AlertDescription>{t("sandbox.checkTrafficDeferred")}</AlertDescription>
          ) : null}
        </Alert>
        {check.warnings?.map((w) => (
          <Alert key={w} className="*:[svg]:text-warning">
            <TriangleAlertIcon />
            <AlertTitle>{t(`sandbox.checkWarnings.${w}.title`)}</AlertTitle>
            <AlertDescription className="flex flex-col items-start gap-2">
              <p>{t(`sandbox.checkWarnings.${w}.description`)}</p>
              {w === "platform_entry_private" && onSwitchToRelay ? (
                <Button variant="outline" size="sm" onClick={onSwitchToRelay}>
                  {t("sandbox.switchToRelay")}
                </Button>
              ) : null}
            </AlertDescription>
          </Alert>
        ))}
      </>
    );
  }
  const reason = checkReason(check.error);
  const strict = strictCheckReason(check.error);
  return (
    <Alert variant="destructive">
      <CircleAlertIcon />
      <AlertTitle>
        {reason
          ? t(`sandbox.checkReasons.${reason}`)
          : strict
            ? t(`targetSettings.strictReasons.${strict}`)
            : check.reachable
              ? t("sandbox.checkUnauthorized")
              : t("sandbox.checkUnreachable")}
      </AlertTitle>
      {check.error ? (
        <AlertDescription>
          <p className="break-all">{check.error}</p>
        </AlertDescription>
      ) : null}
    </Alert>
  );
}

const checkReasons = [
  "daytona_network_tier",
  "daytona_api_key_permissions",
  "daytona_organization_suspended",
  "daytona_region",
  "vercel_plan_hobby",
  "vercel_project_not_found",
] as const;

function checkReason(error: string | undefined): (typeof checkReasons)[number] | null {
  if (!error) return null;
  return checkReasons.find((r) => error.startsWith(`${r}:`)) ?? null;
}
