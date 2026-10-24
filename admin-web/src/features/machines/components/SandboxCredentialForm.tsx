import type { components } from "@opengent/sdk";
import { CheckIcon, CircleAlertIcon, TriangleAlertIcon } from "lucide-react";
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
  targetId: string;
  onSaved?: (c: Credential) => void;
};

/** 沙箱平台账号的 API Key（需求文档 §8.8.3）：保存后立即校验连通性与授权；只写不读。 */
export function SandboxCredentialForm({ tenant, targetId, onSaved }: SandboxCredentialFormProps) {
  const { t } = useTranslation(["machines", "common"]);
  const [apiKey, setApiKey] = useState("");
  const [error, setError] = useState<unknown>(null);
  const [result, setResult] = useState<Credential | null>(null);
  const rejected = rejectedCheck(error);
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.setSandboxCredential({
        path: { target: targetId },
        body: { api_key: apiKey.trim() },
      }),
    invalidate: [machineKeys.target(tenant, targetId)],
    onSuccess: (c) => {
      setResult(c);
      setApiKey("");
      onSaved?.(c);
    },
  });
  return (
    <FieldGroup>
      <Field>
        <FieldLabel htmlFor="sandbox-api-key">{t("machines:sandbox.apiKey")}</FieldLabel>
        <Input
          id="sandbox-api-key"
          type="password"
          autoComplete="off"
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
        <ErrorAlert error={error} />
      ) : null}
      <Button
        className="self-start"
        disabled={apiKey.trim() === "" || save.isPending}
        onClick={() => {
          setError(null);
          save.mutate(undefined, { onError: setError });
        }}
      >
        {save.isPending ? <Spinner data-icon="inline-start" /> : null}
        {t("machines:sandbox.saveAndCheck")}
      </Button>
      {result ? <SandboxCheckResult check={result.check} /> : null}
    </FieldGroup>
  );
}

/** 更换健康的 Key 被拒绝时，错误详情中带有新 Key 的校验结果。 */
function rejectedCheck(err: unknown): Check | null {
  if (!isApiError(err, "INVALID_ARGUMENT")) return null;
  const details = err.details as { field?: string; check?: Check } | undefined;
  return details?.field === "api_key" && details.check ? details.check : null;
}

type SandboxCheckResultProps = { check: Check };

/** 凭据校验结果：连通性与授权。 */
export function SandboxCheckResult({ check }: SandboxCheckResultProps) {
  const { t } = useTranslation("machines");
  if (check.ok) {
    return (
      <>
        <Alert>
          <CheckIcon />
          <AlertTitle>{t("sandbox.checkOk")}</AlertTitle>
        </Alert>
        {check.warnings?.map((w) => (
          <Alert key={w} className="*:[svg]:text-warning">
            <TriangleAlertIcon />
            <AlertTitle>{t(`sandbox.checkWarnings.${w}.title`)}</AlertTitle>
            <AlertDescription>{t(`sandbox.checkWarnings.${w}.description`)}</AlertDescription>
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

/** 驱动在校验错误开头写明的原因代码（Daytona，M7-3）；界面按代码显示说明，原文照常展示。 */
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
