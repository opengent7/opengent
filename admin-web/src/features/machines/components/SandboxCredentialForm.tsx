import type { components } from "@opengent/sdk";
import { useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { machineKeys } from "~/features/machines/api";
import { SandboxStaleRevisionAlert } from "~/features/machines/components/SandboxAlerts";
import { SandboxCheckResult } from "~/features/machines/components/SandboxCheckResult";
import {
  extractSandboxCheckError,
  isStaleSandboxRevision,
  type SandboxRevision,
} from "~/features/machines/sandboxCapabilities";
import { useApiMutation } from "~/hooks/useApiMutation";

export { extractSandboxCheckError, SandboxCheckResult };

type Credential = components["schemas"]["SandboxCredential"];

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
  const queryClient = useQueryClient();
  const [apiKey, setApiKey] = useState("");
  const [error, setError] = useState<unknown>(null);
  const [result, setResult] = useState<Credential | null>(null);
  const rejected = extractSandboxCheckError(error);
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.setSandboxCredential({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { target: targetId },
        body: { ...revision, api_key: apiKey.trim() },
      }),
    invalidate: [machineKeys.target(tenant, targetId), machineKeys.targetLists(tenant)],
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
      ) : isStaleSandboxRevision(error) ? (
        <SandboxStaleRevisionAlert
          error={error}
          onReload={() => {
            setError(null);
            void queryClient.invalidateQueries({ queryKey: machineKeys.target(tenant, targetId) });
          }}
        />
      ) : error ? (
        <ErrorAlert error={error} />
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
