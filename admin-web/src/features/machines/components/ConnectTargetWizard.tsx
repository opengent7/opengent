import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { CheckIcon, CircleIcon, CopyIcon, LoaderCircleIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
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
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  machineKeys,
  nodesQuery,
  sandboxDriversQuery,
  tenantHeaders,
} from "~/features/machines/api";
import { K8sCredentialForm } from "~/features/machines/components/K8sCredentialForm";
import { SandboxCredentialForm } from "~/features/machines/components/SandboxCredentialForm";
import { SSHInstallForm } from "~/features/machines/components/SSHInstallForm";
import {
  emptySandboxInput,
  sandboxBody,
  sandboxInputValid,
  SandboxTargetFields,
  type SandboxInput,
} from "~/features/machines/components/SandboxTargetFields";
import { VisibilityEditor, type Visibility } from "~/features/machines/components/VisibilityEditor";
import { parseLabels } from "~/features/machines/labels";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { cn } from "~/lib/utils";

type Target = components["schemas"]["Target"];
type Token = components["schemas"]["RegistrationToken"];
type Step = "type" | "basics" | "visibility" | "install";
const STEPS: Step[] = ["type", "basics", "visibility", "install"];
/** 沙箱平台需要可用驱动；SSH 主机以 systemd 服务运行实例（需求文档 §8.5.3）。 */
const TYPES = ["docker", "kubernetes", "sandbox", "ssh"] as const;
type TargetType = (typeof TYPES)[number];
/** 资源池只接受 Docker 与 K8s（需求文档 §6.8.7）；资源池机器不分项目，没有可见范围这一步。 */
const POOL_TYPES: readonly TargetType[] = ["docker", "kubernetes"];
const POOL_STEPS: Step[] = ["type", "basics", "install"];

type ConnectTargetWizardProps = {
  tenant: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** 为已有机器添加节点：跳过前三步，直接生成安装命令。 */
  existing?: Target;
  /** 接入平台资源池机器（tenant 为 POOL_TENANT）：只能选 Docker / K8s，没有可见范围，完成后留在资源池页。 */
  pool?: boolean;
};

/**
 * 接入向导（需求文档 §10.2.2）：选择类型 → 基本信息 → 可见范围 → 生成安装命令并等待节点注册（已连接、节点就绪）。
 */
export function ConnectTargetWizard({
  tenant,
  open,
  onOpenChange,
  existing,
  pool = false,
}: ConnectTargetWizardProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation(["machines", "common"]);
  const navigate = useNavigate();
  const [step, setStep] = useState<Step>(existing ? "install" : "type");
  const [type, setType] = useState<TargetType>("docker");
  // K8s 的接入方式（需求文档 §8.3.1）：agent 为模式 A（Operator 安装命令），api 为模式 B（填写集群凭据）。
  const [accessMode, setAccessMode] = useState<"agent" | "api">("agent");
  const [credentialOk, setCredentialOk] = useState(false);
  const [installMethod, setInstallMethod] = useState<"manual" | "ssh">("manual");
  const [sshInstalling, setSSHInstalling] = useState(false);
  const [sandbox, setSandbox] = useState<SandboxInput>(emptySandboxInput);
  const drivers = useQuery({
    ...sandboxDriversQuery(tenant),
    enabled: open && !existing && !pool,
  });
  const steps = pool ? POOL_STEPS : STEPS;
  const types = pool ? POOL_TYPES : TYPES;
  const setupDone: Step = pool ? "basics" : "visibility";
  const driverList = drivers.data?.items ?? [];
  const available = (x: TargetType) => x !== "sandbox" || driverList.length > 0;
  const kind: TargetType = existing?.type ?? type;
  const [name, setName] = useState("");
  const [labelsText, setLabelsText] = useState("");
  const [visibility, setVisibility] = useState<Visibility>({ mode: "tenant", project_ids: [] });
  const [target, setTarget] = useState<Target | null>(existing ?? null);
  const [token, setToken] = useState<Token | null>(null);
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const labels = parseLabels(labelsText);

  const nodes = useQuery({
    ...nodesQuery(tenant, target?.id ?? "", true),
    enabled: open && step === "install" && Boolean(target && (token || kind === "ssh")),
  });
  const registered = nodes.data?.items ?? [];
  const connected = registered.length > 0;
  const ready = registered.some((n) => n.status === "ready");

  const create = useApiMutation({
    mutationFn: async () => {
      const created =
        target ??
        (await api.targets.create({
          headers: tenantHeaders(tenant),
          body: {
            name: name.trim(),
            type,
            // 资源池机器至少 gVisor（服务端同样会提升）。
            min_sandbox_level: pool ? "gvisor" : "standard",
            labels: labels.labels,
            access_mode: type === "kubernetes" ? accessMode : "agent",
            ...(type === "sandbox" ? { sandbox: sandboxBody(sandbox) } : {}),
          },
        }));
      setTarget(created);
      if (!pool && visibility.mode === "projects") {
        await api.targets.setVisibility({
          path: { target: created.id },
          headers: tenantHeaders(tenant),
          body: visibility,
        });
      }
      // API 直连与沙箱平台不注册节点：下一步填写凭据。
      if (created.access_mode === "api" || created.type === "sandbox") return null;
      return api.targets.createRegistrationToken({
        path: { target: created.id },
        headers: tenantHeaders(tenant),
      });
    },
    invalidate: [machineKeys.targets(tenant)],
    onSuccess: (tok) => {
      setToken(tok);
      setStep("install");
    },
  });
  const issueToken = useApiMutation({
    mutationFn: () =>
      api.targets.createRegistrationToken({
        path: { target: target!.id },
        headers: tenantHeaders(tenant),
      }),
    onSuccess: (tok) => setToken(tok),
  });

  function close(next: boolean) {
    if (!next && sshInstalling) return;
    if (!next) {
      setStep(existing ? "install" : "type");
      setType("docker");
      setAccessMode("agent");
      setCredentialOk(false);
      setInstallMethod("manual");
      setSSHInstalling(false);
      setSandbox(emptySandboxInput);
      setName("");
      setLabelsText("");
      setVisibility({ mode: "tenant", project_ids: [] });
      setTarget(existing ?? null);
      setToken(null);
      setCopied(false);
      setError(null);
    }
    onOpenChange(next);
  }

  const index = steps.indexOf(step);
  const nameInvalid = name.trim() === "" ? t("machines:validation.name") : null;
  const visibilityInvalid = visibility.mode === "projects" && visibility.project_ids.length === 0;

  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent
        className="max-h-[90dvh] overflow-y-auto sm:max-w-xl"
        showCloseButton={!sshInstalling}
      >
        <DialogHeader>
          <DialogTitle>
            {existing
              ? t("machines:wizard.addNode", { name: existing.name })
              : pool
                ? t("machines:pool.wizardTitle")
                : t("machines:wizard.title")}
          </DialogTitle>
          <DialogDescription>
            {step === "install" && kind === "ssh"
              ? t("machines:sshInstall.description")
              : step === "install" &&
                  (kind === "sandbox" || (kind === "kubernetes" && accessMode === "api"))
                ? t("machines:wizard.steps.credentials.description")
                : t(`machines:wizard.steps.${step}.description`)}
          </DialogDescription>
        </DialogHeader>
        {existing ? null : (
          <ol
            className="flex items-center gap-2 text-xs"
            aria-label={t("machines:wizard.progress")}
          >
            {steps.map((s, i) => (
              <li
                key={s}
                aria-current={s === step ? "step" : undefined}
                className={cn("flex items-center gap-1.5", i > index && "text-muted-foreground")}
              >
                <span
                  className={cn(
                    "flex size-5 items-center justify-center rounded-full border text-[0.625rem] tabular-nums",
                    i < index && "border-primary bg-primary text-primary-foreground",
                    i === index && "border-primary",
                  )}
                >
                  {i < index ? <CheckIcon className="size-3" /> : i + 1}
                </span>
                {s === "install" &&
                (kind === "sandbox" || (kind === "kubernetes" && accessMode === "api"))
                  ? t("machines:wizard.steps.credentials.title")
                  : t(`machines:wizard.steps.${s}.title`)}
                {i < steps.length - 1 ? (
                  <span className="mx-1 h-px w-4 bg-border" aria-hidden />
                ) : null}
              </li>
            ))}
          </ol>
        )}

        {error ? <ErrorAlert error={error} /> : null}

        {step === "type" ? (
          <ToggleGroup
            variant="outline"
            orientation="vertical"
            className="w-full"
            aria-label={t("machines:fields.type")}
            value={[type]}
            onValueChange={(v) => {
              const next = v[0];
              if (
                next === "docker" ||
                next === "kubernetes" ||
                next === "sandbox" ||
                next === "ssh"
              )
                setType(next);
            }}
          >
            {types.map((x) => (
              <ToggleGroupItem
                key={x}
                value={x}
                disabled={!available(x)}
                className="h-auto justify-start py-2"
              >
                <div className="flex w-full items-center justify-between gap-2 text-left">
                  <div className="flex flex-col">
                    <span className="font-medium">{t(`machines:types.${x}`)}</span>
                    <span className="font-normal text-wrap text-muted-foreground">
                      {t(`machines:typeHelp.${x}`)}
                    </span>
                  </div>
                  {available(x) ? null : (
                    <Badge variant="outline">{t("machines:sandbox.noDriver")}</Badge>
                  )}
                </div>
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        ) : null}
        {step === "type" && pool ? (
          <p className="text-xs text-muted-foreground">{t("machines:pool.wizardHelp")}</p>
        ) : null}
        {step === "type" && type === "ssh" ? (
          <p className="text-xs text-muted-foreground">{t("machines:trustedHost.description")}</p>
        ) : null}
        {/* 资源池只接入 Agent 模式（Operator），没有 API 直连。 */}
        {step === "type" && type === "kubernetes" && !pool ? (
          <Field>
            <FieldLabel>{t("machines:k8sApi.accessMode")}</FieldLabel>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("machines:k8sApi.accessMode")}
              value={[accessMode]}
              onValueChange={(v) => {
                if (v[0] === "agent" || v[0] === "api") setAccessMode(v[0]);
              }}
            >
              {(["agent", "api"] as const).map((m) => (
                <ToggleGroupItem key={m} value={m}>
                  {t(`machines:k8sApi.accessModes.${m}`)}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
            <FieldDescription>{t(`machines:k8sApi.accessModeHelp.${accessMode}`)}</FieldDescription>
          </Field>
        ) : null}

        {step === "type" && type === "sandbox" ? (
          <SandboxTargetFields
            drivers={driverList}
            relayAvailable={drivers.data?.relay_available ?? false}
            relaySelectable={drivers.data?.relay_selectable ?? false}
            value={sandbox}
            onChange={setSandbox}
          />
        ) : null}

        {step === "basics" ? (
          <FieldGroup>
            <Field data-invalid={Boolean(nameInvalid && name !== "")}>
              <FieldLabel htmlFor="target-name">{t("machines:fields.name")}</FieldLabel>
              <Input
                id="target-name"
                autoFocus
                maxLength={100}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </Field>
            <Field data-invalid={labels.invalid.length > 0}>
              <FieldLabel htmlFor="target-labels">{t("machines:fields.labels")}</FieldLabel>
              <Textarea
                id="target-labels"
                rows={2}
                placeholder="env=prod, zone=sh-a"
                value={labelsText}
                onChange={(e) => setLabelsText(e.target.value)}
              />
              <FieldDescription>{t("machines:labelsHelp")}</FieldDescription>
              {labels.invalid.length > 0 ? (
                <FieldError>
                  {t("machines:validation.labels", { items: labels.invalid.join(", ") })}
                </FieldError>
              ) : null}
            </Field>
          </FieldGroup>
        ) : null}

        {step === "visibility" ? (
          <VisibilityEditor tenant={tenant} value={visibility} onChange={setVisibility} />
        ) : null}

        {step === "install" && kind === "ssh" && target ? (
          <>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("machines:sshInstall.method")}
              disabled={sshInstalling}
              value={[installMethod]}
              onValueChange={(values) => {
                if (values[0] === "manual" || values[0] === "ssh") setInstallMethod(values[0]);
              }}
            >
              <ToggleGroupItem value="manual">{t("machines:sshInstall.manual")}</ToggleGroupItem>
              <ToggleGroupItem value="ssh">{t("machines:sshInstall.ssh")}</ToggleGroupItem>
            </ToggleGroup>
            <div hidden={installMethod !== "ssh"}>
              <SSHInstallForm
                key={`${tenant}:${target.id}`}
                tenant={tenant}
                targetId={target.id}
                active={installMethod === "ssh"}
                onBusyChange={setSSHInstalling}
              />
            </div>
          </>
        ) : null}

        {step === "install" && target?.type === "sandbox" ? (
          <SandboxCredentialForm
            tenant={tenant}
            targetId={target.id}
            onSaved={(c) => setCredentialOk(c.check.ok)}
          />
        ) : step === "install" && target?.access_mode === "api" ? (
          <K8sCredentialForm
            tenant={tenant}
            targetId={target.id}
            onSaved={(c) => setCredentialOk(c.check.ok)}
          />
        ) : step === "install" && (kind !== "ssh" || installMethod === "manual") ? (
          token ? (
            <div className="flex flex-col gap-4">
              <Field>
                <FieldLabel htmlFor="install-command">{t("machines:wizard.command")}</FieldLabel>
                <Textarea
                  id="install-command"
                  readOnly
                  rows={4}
                  value={token.install_command}
                  className="font-mono text-xs"
                />
                <FieldDescription>
                  {t(
                    kind === "kubernetes"
                      ? "machines:wizard.tokenExpiresKubernetes"
                      : "machines:wizard.tokenExpires",
                    { when: formatDateTime(token.expires_at) },
                  )}
                </FieldDescription>
                <Button
                  variant="outline"
                  className="self-start"
                  onClick={() =>
                    void navigator.clipboard
                      .writeText(token.install_command)
                      .then(() => setCopied(true))
                  }
                >
                  {copied ? (
                    <CheckIcon data-icon="inline-start" />
                  ) : (
                    <CopyIcon data-icon="inline-start" />
                  )}
                  {copied ? t("common:actions.copied") : t("common:actions.copy")}
                </Button>
              </Field>
              <ul
                className="flex flex-col gap-2 text-xs"
                aria-label={t("machines:wizard.registration")}
              >
                <Progress
                  done={connected}
                  active
                  label={t(
                    kind === "kubernetes"
                      ? "machines:wizard.waitConnectedKubernetes"
                      : "machines:wizard.waitConnected",
                  )}
                />
                <Progress
                  done={ready}
                  active={connected}
                  label={t(
                    kind === "kubernetes"
                      ? "machines:wizard.waitReadyKubernetes"
                      : "machines:wizard.waitReady",
                  )}
                />
              </ul>
            </div>
          ) : (
            <div className="flex flex-col items-start gap-3">
              <p className="text-xs text-muted-foreground">{t("machines:wizard.issueHelp")}</p>
              <Button disabled={issueToken.isPending} onClick={() => issueToken.mutate()}>
                {issueToken.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("machines:wizard.issue")}
              </Button>
            </div>
          )
        ) : null}

        <DialogFooter>
          {step !== "install" && index > 0 ? (
            <Button variant="outline" onClick={() => setStep(steps[index - 1]!)}>
              {t("common:actions.back")}
            </Button>
          ) : null}
          {step === "type" ? (
            <Button
              disabled={type === "sandbox" && !sandboxInputValid(sandbox)}
              onClick={() => setStep("basics")}
            >
              {t("common:actions.next")}
            </Button>
          ) : null}
          {step === "basics" && step !== setupDone ? (
            <Button
              disabled={Boolean(nameInvalid) || labels.invalid.length > 0}
              onClick={() => setStep("visibility")}
            >
              {t("common:actions.next")}
            </Button>
          ) : null}
          {step === setupDone ? (
            <Button
              disabled={
                create.isPending ||
                (pool ? Boolean(nameInvalid) || labels.invalid.length > 0 : visibilityInvalid)
              }
              onClick={() => {
                setError(null);
                create.mutate(undefined, { onError: setError });
              }}
            >
              {create.isPending ? <Spinner data-icon="inline-start" /> : null}
              {(type === "kubernetes" && accessMode === "api") || type === "sandbox"
                ? t("machines:wizard.createApi")
                : t("machines:wizard.create")}
            </Button>
          ) : null}
          {step === "install" ? (
            (ready || credentialOk) && target && !existing ? (
              <Button
                disabled={sshInstalling}
                onClick={() => {
                  close(false);
                  void (pool
                    ? navigate({ to: "/platform/pool/$targetId", params: { targetId: target.id } })
                    : navigate({
                        to: "/t/$tenantSlug/targets/$targetId",
                        params: { tenantSlug: tenant, targetId: target.id },
                      }));
                }}
              >
                {t("machines:wizard.finish")}
              </Button>
            ) : (
              <Button
                variant={ready ? "default" : "outline"}
                disabled={sshInstalling}
                onClick={() => close(false)}
              >
                {ready ? t("common:actions.done") : t("machines:wizard.later")}
              </Button>
            )
          ) : null}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

type ProgressProps = { done: boolean; active: boolean; label: string };

function Progress({ done, active, label }: ProgressProps) {
  return (
    <li className={cn("flex items-center gap-2", !active && !done && "text-muted-foreground")}>
      {done ? (
        <CheckIcon className="size-4 text-success-foreground" aria-hidden />
      ) : active ? (
        <LoaderCircleIcon className="size-4 animate-spin text-muted-foreground" aria-hidden />
      ) : (
        <CircleIcon className="size-4" aria-hidden />
      )}
      <span>{label}</span>
    </li>
  );
}
