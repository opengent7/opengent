import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { CheckIcon, CircleAlertIcon, CopyIcon, TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { machineKeys, tenantHeaders } from "~/features/machines/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Credential = components["schemas"]["K8sCredential"];
type Check = components["schemas"]["K8sCredentialCheck"];
const KINDS = ["kubeconfig", "token"] as const;

type K8sCredentialFormProps = {
  tenant: string;
  targetId: string;
  onSaved?: (c: Credential) => void;
};

/**
 * K8s API 直连凭据（需求文档 §8.3.1 模式 B、§10.2.2）：先在集群中执行最小权限 RBAC 清单，再填写 kubeconfig 或
 * API Server + CA + Token。保存后立即校验，逐项列出缺少的权限。凭据只写不读。
 */
export function K8sCredentialForm({ tenant, targetId, onSaved }: K8sCredentialFormProps) {
  const { t } = useTranslation(["machines", "common"]);
  const rbac = useQuery({
    queryKey: [...machineKeys.target(tenant, targetId), "k8s-rbac"],
    queryFn: () =>
      api.targets.getK8sRbac({ path: { target: targetId }, headers: tenantHeaders(tenant) }),
  });
  const [kind, setKind] = useState<(typeof KINDS)[number]>("token");
  const [kubeconfig, setKubeconfig] = useState("");
  const [apiServer, setApiServer] = useState("");
  const [ca, setCa] = useState("");
  const [token, setToken] = useState("");
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [result, setResult] = useState<Credential | null>(null);
  const rejected = rejectedCheck(error);
  const valid =
    kind === "kubeconfig"
      ? kubeconfig.trim() !== ""
      : /^https:\/\/\S+$/.test(apiServer) && ca.trim() !== "" && token.trim() !== "";
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.setK8sCredential({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
        body:
          kind === "kubeconfig"
            ? { kind, kubeconfig, insecure_skip_tls_verify: false }
            : {
                kind,
                api_server: apiServer,
                ca_pem: ca,
                token: token.trim(),
                insecure_skip_tls_verify: false,
              },
      }),
    invalidate: [machineKeys.target(tenant, targetId)],
    onSuccess: (c) => {
      setResult(c);
      setToken("");
      setKubeconfig("");
      onSaved?.(c);
    },
  });

  return (
    <FieldGroup>
      <Field>
        <FieldLabel htmlFor="k8s-rbac">{t("machines:k8sApi.rbac")}</FieldLabel>
        {rbac.isPending ? (
          <Skeleton className="h-24" />
        ) : rbac.isError ? (
          <ErrorAlert error={rbac.error} />
        ) : (
          <>
            <Textarea
              id="k8s-rbac"
              readOnly
              rows={4}
              value={rbac.data.manifest}
              className="font-mono text-xs"
            />
            <FieldDescription>{t("machines:k8sApi.rbacHelp")}</FieldDescription>
            <Button
              variant="outline"
              size="sm"
              className="self-start"
              onClick={() =>
                void navigator.clipboard.writeText(rbac.data.manifest).then(() => setCopied(true))
              }
            >
              {copied ? (
                <CheckIcon data-icon="inline-start" />
              ) : (
                <CopyIcon data-icon="inline-start" />
              )}
              {copied ? t("common:actions.copied") : t("common:actions.copy")}
            </Button>
          </>
        )}
      </Field>
      <Field>
        <FieldLabel>{t("machines:k8sApi.kind")}</FieldLabel>
        <ToggleGroup
          variant="outline"
          size="sm"
          aria-label={t("machines:k8sApi.kind")}
          value={[kind]}
          onValueChange={(v) => v[0] && setKind(v[0] as (typeof KINDS)[number])}
        >
          {KINDS.map((k) => (
            <ToggleGroupItem key={k} value={k}>
              {t(`machines:k8sApi.kinds.${k}`)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      </Field>
      {kind === "kubeconfig" ? (
        <Field>
          <FieldLabel htmlFor="k8s-kubeconfig">kubeconfig</FieldLabel>
          <Textarea
            id="k8s-kubeconfig"
            rows={5}
            className="font-mono text-xs"
            value={kubeconfig}
            onChange={(e) => setKubeconfig(e.target.value)}
          />
          <FieldDescription>{t("machines:k8sApi.kubeconfigHelp")}</FieldDescription>
        </Field>
      ) : (
        <>
          <Field>
            <FieldLabel htmlFor="k8s-server">{t("machines:k8sApi.apiServer")}</FieldLabel>
            <Input
              id="k8s-server"
              className="font-mono"
              placeholder="https://203.0.113.10:6443"
              value={apiServer}
              onChange={(e) => setApiServer(e.target.value.trim())}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="k8s-ca">{t("machines:k8sApi.ca")}</FieldLabel>
            <Textarea
              id="k8s-ca"
              rows={3}
              className="font-mono text-xs"
              value={ca}
              onChange={(e) => setCa(e.target.value)}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="k8s-token">{t("machines:k8sApi.token")}</FieldLabel>
            <Input
              id="k8s-token"
              type="password"
              autoComplete="off"
              value={token}
              onChange={(e) => setToken(e.target.value)}
            />
            <FieldDescription>{t("machines:k8sApi.tokenHelp")}</FieldDescription>
          </Field>
        </>
      )}
      {rejected ? (
        <>
          <Alert variant="destructive">
            <CircleAlertIcon />
            <AlertTitle>{t("machines:k8sApi.rotationRejected")}</AlertTitle>
          </Alert>
          <K8sCheckResult check={rejected} />
        </>
      ) : error ? (
        <ErrorAlert error={error} />
      ) : null}
      <Button
        className="self-start"
        disabled={!valid || save.isPending}
        onClick={() => {
          setError(null);
          save.mutate(undefined, { onError: setError });
        }}
      >
        {save.isPending ? <Spinner data-icon="inline-start" /> : null}
        {t("machines:k8sApi.saveAndCheck")}
      </Button>
      {result ? <K8sCheckResult check={result.check} /> : null}
    </FieldGroup>
  );
}

/** 在线轮换被拒绝时（当前凭据健康而新凭据未通过校验）错误详情中带有新凭据的校验结果。 */
function rejectedCheck(err: unknown): Check | null {
  if (!isApiError(err, "INVALID_ARGUMENT")) return null;
  const details = err.details as { field?: string; check?: Check } | undefined;
  return details?.field === "credential" && details.check ? details.check : null;
}

type K8sCheckResultProps = { check: Check };

/** 凭据校验结果：连通性与版本、逐项缺少的权限、StorageClass 与 RuntimeClass，以及不影响健康的告警。 */
export function K8sCheckResult({ check }: K8sCheckResultProps) {
  return (
    <div className="flex flex-col gap-3">
      <K8sCheckStatus check={check} />
      {(check.warnings ?? []).map((w) => (
        <K8sCheckWarning key={w.code} warning={w} />
      ))}
    </div>
  );
}

function K8sCheckStatus({ check }: K8sCheckResultProps) {
  const { t } = useTranslation("machines");
  if (check.ok) {
    return (
      <Alert>
        <CheckIcon />
        <AlertTitle>{t("k8sApi.checkOk", { version: check.version ?? "" })}</AlertTitle>
        <AlertDescription>
          <div className="flex flex-wrap gap-1.5">
            {check.storage_classes.map((s) => (
              <Badge key={s} variant="outline">
                {s}
              </Badge>
            ))}
            {check.runtime_classes.map((r) => (
              <Badge key={r} variant="secondary">
                {r}
              </Badge>
            ))}
          </div>
        </AlertDescription>
      </Alert>
    );
  }
  return (
    <Alert variant="destructive">
      <CircleAlertIcon />
      <AlertTitle>
        {check.reachable
          ? t("k8sApi.checkMissing", { count: check.missing.length })
          : t("k8sApi.checkUnreachable")}
      </AlertTitle>
      <AlertDescription>
        {check.error ? <p className="break-all">{check.error}</p> : null}
        {check.missing.length > 0 ? (
          <ul aria-label={t("k8sApi.missing")} className="list-inside list-disc font-mono text-xs">
            {check.missing.map((m) => (
              <li key={m}>{m}</li>
            ))}
          </ul>
        ) : null}
      </AlertDescription>
    </Alert>
  );
}

type Warning = components["schemas"]["K8sCredentialWarning"];
const KNOWN_WARNINGS = ["custom_image_pull_secret"] as const;
type KnownWarning = (typeof KNOWN_WARNINGS)[number];

function isKnownWarning(code: string): code is KnownWarning {
  return (KNOWN_WARNINGS as readonly string[]).includes(code);
}

/**
 * 不影响凭据健康的告警（例如隧道组件缺少写入 og-registry 拉取 Secret 的权限，只影响自定义镜像的实例）。已知代码用界面
 * 语言的文案与处理建议，未知代码显示服务端按 Accept-Language 本地化的说明；校验时的原文作为补充细节。
 */
function K8sCheckWarning({ warning }: { warning: Warning }) {
  const { t } = useTranslation("machines");
  const known = isKnownWarning(warning.code) ? warning.code : undefined;
  return (
    <Alert>
      <TriangleAlertIcon className="text-warning-foreground" />
      <AlertTitle>
        {known ? t(`k8sApi.warnings.${known}.title`) : t("k8sApi.warningTitle")}
      </AlertTitle>
      <AlertDescription>
        <p>{known ? t(`k8sApi.warnings.${known}.help`) : warning.message}</p>
        {warning.detail ? (
          <p className="font-mono text-xs break-all text-muted-foreground">{warning.detail}</p>
        ) : null}
      </AlertDescription>
    </Alert>
  );
}
