import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import {
  CheckIcon,
  ChevronDownIcon,
  ChevronRightIcon,
  CircleIcon,
  LoaderCircleIcon,
} from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  k8sRbacManifestQuery,
  machineKeys,
  nodesQuery,
  normalizeTarget,
  sandboxDriversQuery,
  tenantHeaders,
} from "~/features/machines/api";
import type { Visibility } from "~/features/machines/components/VisibilityEditor";
import {
  emptyK8sCredential,
  extractK8sCheckError,
  isK8sCredentialDirty,
  k8sCredentialBody,
  type K8sCredentialInputState,
  k8sCredentialValid,
} from "~/features/machines/k8sCredential";
import { parseLabels } from "~/features/machines/labels";
import {
  extractSandboxCheckError,
  sameConfigurationSchema,
} from "~/features/machines/sandboxCapabilities";
import {
  applyPlatformChoice,
  emptySandboxInput,
  flattenSandboxOptions,
  isSandboxInputDirty,
  sandboxAdvancedHasErrors,
  sandboxBody,
  type SandboxInput,
  sandboxInputValid,
  type SandboxPlatformOption,
  suggestSandboxName,
  usesSandboxTrafficUrl,
} from "~/features/machines/sandboxInput";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { cn } from "~/lib/utils";

const loadK8sCredentialFields = () =>
  import("~/features/machines/components/K8sCredentialForm").then((m) => ({
    default: m.K8sCredentialFields,
  }));
const loadK8sCheckResult = () =>
  import("~/features/machines/components/K8sCredentialForm").then((m) => ({
    default: m.K8sCheckResult,
  }));
const loadSandboxTargetFields = () =>
  import("~/features/machines/components/SandboxTargetFields").then((m) => ({
    default: m.SandboxTargetFields,
  }));
const loadSandboxAdvancedFields = () =>
  import("~/features/machines/components/SandboxTargetFields").then((m) => ({
    default: m.SandboxAdvancedFields,
  }));
const loadSandboxCheckResult = () =>
  import("~/features/machines/components/SandboxCheckResult").then((m) => ({
    default: m.SandboxCheckResult,
  }));
const loadSSHInstallForm = () =>
  import("~/features/machines/components/SSHInstallForm").then((m) => ({
    default: m.SSHInstallForm,
  }));
const loadVisibilityEditor = () =>
  import("~/features/machines/components/VisibilityEditor").then((m) => ({
    default: m.VisibilityEditor,
  }));

type Target = components["schemas"]["Target"];
type Token = components["schemas"]["RegistrationToken"];
type SandboxCheck = components["schemas"]["SandboxCheck"];
type K8sCheck = components["schemas"]["K8sCredentialCheck"];
type View = "configure" | "install";
const AGENT_STEPS: View[] = ["configure", "install"];
const TYPES = ["docker", "kubernetes", "sandbox", "ssh"] as const;
type TargetType = (typeof TYPES)[number];
const POOL_TYPES: readonly TargetType[] = ["docker", "kubernetes"];

type ConnectTargetWizardProps = {
  tenant: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  existing?: Target;
  pool?: boolean;
};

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
  const queryClient = useQueryClient();

  const [view, setView] = useState<View>(existing ? "install" : "configure");
  const [type, setType] = useState<TargetType>("docker");
  const [accessMode, setAccessMode] = useState<"agent" | "api">("agent");
  const [installMethod, setInstallMethod] = useState<"manual" | "ssh">("manual");
  const [sshOpened, setSshOpened] = useState(false);
  const [sshInstalling, setSSHInstalling] = useState(false);

  const [sandbox, setSandbox] = useState<SandboxInput>(emptySandboxInput);
  const [sandboxApiKey, setSandboxApiKey] = useState("");
  const [sandboxCheck, setSandboxCheck] = useState<SandboxCheck | null>(null);

  const [k8sCred, setK8sCred] = useState<K8sCredentialInputState>(emptyK8sCredential);
  const [k8sCheck, setK8sCheck] = useState<K8sCheck | null>(null);

  const [name, setName] = useState("");
  const [nameTouched, setNameTouched] = useState(false);
  const [labelsText, setLabelsText] = useState("");
  const [visibility, setVisibility] = useState<Visibility>({ mode: "tenant", project_ids: [] });
  const [advancedOpen, setAdvancedOpen] = useState(false);

  const [target, setTarget] = useState<Target | null>(existing ?? null);
  const [token, setToken] = useState<Token | null>(null);
  const [error, setError] = useState<unknown>(null);

  const nameInputRef = useRef<HTMLInputElement>(null);
  const probeSeqRef = useRef(0);
  const sessionSeqRef = useRef(0);
  const targetRef = useRef<Target | null>(existing ?? null);

  useEffect(
    () => () => {
      sessionSeqRef.current += 1;
      probeSeqRef.current += 1;
    },
    [],
  );

  const drivers = useQuery({
    ...sandboxDriversQuery(tenant),
    enabled: open && !existing && !pool && type === "sandbox",
  });
  const k8sRbac = useQuery({
    ...k8sRbacManifestQuery(tenant),
    enabled: open && !existing && !pool && type === "kubernetes" && accessMode === "api",
  });

  const getExistingTargetNames = () =>
    queryClient
      .getQueryData<{ items: Target[] }>(machineKeys.targetList(tenant))
      ?.items.map((x) => x.name) ?? [];

  const types = pool ? POOL_TYPES : TYPES;
  const driverList = drivers.data?.selectable ?? [];
  const sandboxOptions = flattenSandboxOptions(driverList);
  const sandboxUnavailable = !drivers.isPending && !drivers.isError && sandboxOptions.length === 0;
  const available = (x: TargetType) => x !== "sandbox" || !sandboxUnavailable;
  const kind: TargetType = target?.type ?? existing?.type ?? type;
  const isDirectSandbox = !existing && type === "sandbox";
  const isDirectK8s = !existing && !pool && type === "kubernetes" && accessMode === "api";
  const isDirectSingleScreen = isDirectSandbox || isDirectK8s;
  const selectedSandboxOptionValid =
    !drivers.isError &&
    !drivers.isPending &&
    sandboxOptions.some(
      (o) =>
        o.driver === sandbox.driver &&
        o.hosting === sandbox.hosting &&
        sameConfigurationSchema(o.meta.configuration_schema, sandbox.schema),
    ) &&
    (sandbox.platformEntry !== "relay" || drivers.data?.relay_selectable === true);

  const singleSandboxOption =
    isDirectSandbox &&
    sandbox.driver === "" &&
    !drivers.isPending &&
    !drivers.isError &&
    sandboxOptions.length === 1 &&
    sandboxOptions[0]?.driver
      ? sandboxOptions[0]
      : undefined;

  if (singleSandboxOption) {
    setSandbox(applyPlatformChoice(sandbox, singleSandboxOption));
    if (!nameTouched && name === "") {
      setName(
        suggestSandboxName(
          singleSandboxOption.driver,
          singleSandboxOption.hosting,
          getExistingTargetNames(),
        ),
      );
    }
  }

  const labels = parseLabels(labelsText);
  const nameInvalid = name.trim() === "" ? t("machines:validation.name") : null;
  const visibilityInvalid =
    !pool && visibility.mode === "projects" && visibility.project_ids.length === 0;
  const advancedHasErrors =
    labels.invalid.length > 0 ||
    visibilityInvalid ||
    (isDirectSandbox && sandboxAdvancedHasErrors(sandbox));

  const nodes = useQuery({
    ...nodesQuery(tenant, target?.id ?? "", true),
    enabled: open && view === "install" && Boolean(target && (token || kind === "ssh")),
  });
  const registered = nodes.data?.items ?? [];
  const connected = registered.length > 0;
  const ready = registered.some((n) => n.status === "ready");
  const activeTargetId = target?.id;

  useEffect(() => {
    if (!activeTargetId || (!connected && !ready)) return;
    void queryClient.invalidateQueries({ queryKey: machineKeys.targetLists(tenant) });
    void queryClient.invalidateQueries({ queryKey: machineKeys.target(tenant, activeTargetId) });
    void queryClient.invalidateQueries({ queryKey: machineKeys.allNodes(tenant) });
  }, [activeTargetId, connected, ready, queryClient, tenant]);

  function invalidateProbes() {
    probeSeqRef.current += 1;
    setSandboxCheck(null);
    setK8sCheck(null);
    setError(null);
  }

  function handleTypeChange(next: TargetType) {
    if (next === type) return;
    invalidateProbes();
    setType(next);
    if (next === "sandbox") {
      if (sandbox.driver === "" && sandboxOptions.length === 1 && sandboxOptions[0]) {
        const only = sandboxOptions[0];
        setSandbox((prev) => applyPlatformChoice(prev, only));
        if (!nameTouched) {
          setName(suggestSandboxName(only.driver, only.hosting, getExistingTargetNames()));
        }
      }
      return;
    }
    setSandboxApiKey("");
  }

  function handleAccessModeChange(next: "agent" | "api") {
    if (next === accessMode) return;
    invalidateProbes();
    setAccessMode(next);
  }

  function handleSandboxChange(next: SandboxInput) {
    invalidateProbes();
    const addressingChanged = next.schema?.option_specs.some(
      (spec) => spec.addressing && next.extraOptions[spec.key] !== sandbox.extraOptions[spec.key],
    );
    if (
      sandboxApiKey &&
      (next.endpoint !== sandbox.endpoint ||
        next.sandboxUrl !== sandbox.sandboxUrl ||
        next.teamId !== sandbox.teamId ||
        next.projectId !== sandbox.projectId ||
        next.platformRegion !== sandbox.platformRegion ||
        addressingChanged)
    )
      setSandboxApiKey("");
    setSandbox(next);
  }

  function handleSandboxPlatformSelect(opt: SandboxPlatformOption) {
    invalidateProbes();
    setSandboxApiKey("");
    if (!nameTouched) {
      setName(suggestSandboxName(opt.driver, opt.hosting, getExistingTargetNames()));
    }
  }

  function handleSandboxApiKeyChange(nextKey: string) {
    invalidateProbes();
    setSandboxApiKey(nextKey);
  }

  function handleK8sCredChange(next: K8sCredentialInputState) {
    invalidateProbes();
    setK8sCred(next);
  }

  const createAgent = useMutation({
    mutationFn: async (sessionSeq: number) => {
      const created = await api.targets.create({
        headers: tenantHeaders(tenant),
        body: {
          name: name.trim(),
          type,
          min_sandbox_level: pool ? "gvisor" : "standard",
          labels: labels.labels,
          access_mode: "agent",
          ...(!pool && visibility.mode === "projects" ? { visibility } : {}),
        },
      });
      void queryClient.invalidateQueries({ queryKey: machineKeys.targetLists(tenant) });
      if (sessionSeq === sessionSeqRef.current) {
        targetRef.current = created;
        setTarget(created);
        setView("install");
      }
      const tok = await api.targets.createRegistrationToken({
        path: { target: created.id },
        headers: tenantHeaders(tenant),
      });
      return { created, tok };
    },
    onSuccess: ({ tok }, sessionSeq) => {
      if (sessionSeq !== sessionSeqRef.current) return;
      setError(null);
      setToken(tok);
    },
    onError: (err, sessionSeq) => {
      if (sessionSeq !== sessionSeqRef.current) return;
      setError(err);
      if (isApiError(err, "CONFLICT")) {
        nameInputRef.current?.focus();
      }
    },
  });

  const issueToken = useMutation({
    mutationFn: async ({ targetId }: { sessionSeq: number; targetId: string }) =>
      api.targets.createRegistrationToken({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
      }),
    onSuccess: (tok, vars) => {
      if (vars.sessionSeq !== sessionSeqRef.current || targetRef.current?.id !== vars.targetId) {
        return;
      }
      setError(null);
      setToken(tok);
    },
    onError: (err, vars) => {
      if (vars.sessionSeq !== sessionSeqRef.current || targetRef.current?.id !== vars.targetId) {
        return;
      }
      setError(err);
    },
  });

  const testSandbox = useMutation({
    mutationFn: async (_seq: number) =>
      api.targets.checkSandboxDriver({
        headers: tenantHeaders(tenant),
        body: {
          sandbox: sandboxBody(sandbox),
          credential: { api_key: sandboxApiKey.trim() },
        },
      }),
    onSuccess: (check, seq) => {
      if (seq !== probeSeqRef.current) return;
      setError(null);
      setSandboxCheck(check);
    },
    onError: (err, seq) => {
      if (seq !== probeSeqRef.current) return;
      setSandboxCheck(null);
      setError(err);
    },
  });

  const saveSandbox = useMutation({
    mutationFn: async (_sessionSeq: number) =>
      api.targets.create({
        headers: tenantHeaders(tenant),
        body: {
          name: name.trim(),
          type: "sandbox",
          min_sandbox_level: "standard",
          labels: labels.labels,
          access_mode: "agent",
          sandbox: sandboxBody(sandbox),
          sandbox_credential: { api_key: sandboxApiKey.trim() },
          ...(visibility.mode === "projects" ? { visibility } : {}),
        },
      }),
    onSuccess: async (created, sessionSeq) => {
      await queryClient.invalidateQueries({ queryKey: machineKeys.targetLists(tenant) });
      const warnings = normalizeTarget(created).sandbox?.check?.warnings ?? [];
      toast.add({
        type: warnings.length > 0 ? "warning" : "success",
        title: t(
          warnings.length > 0 ? "machines:wizard.savedWithWarnings" : "machines:wizard.saved",
        ),
      });
      if (sessionSeq !== sessionSeqRef.current) return;
      resetAndClose();
      void navigate({
        to: "/t/$tenantSlug/targets/$targetId",
        params: { tenantSlug: tenant, targetId: created.id },
      });
    },
    onError: (err, sessionSeq) => {
      if (sessionSeq !== sessionSeqRef.current) return;
      const failedCheck = extractSandboxCheckError(err);
      if (failedCheck) {
        setError(null);
        setSandboxCheck(failedCheck);
        return;
      }
      setSandboxCheck(null);
      setError(err);
      if (isApiError(err, "CONFLICT")) {
        nameInputRef.current?.focus();
      }
    },
  });

  const testK8s = useMutation({
    mutationFn: async (_seq: number) =>
      api.targets.checkK8sCredential({
        headers: tenantHeaders(tenant),
        body: k8sCredentialBody(k8sCred),
      }),
    onSuccess: (check, seq) => {
      if (seq !== probeSeqRef.current) return;
      setError(null);
      setK8sCheck(check);
    },
    onError: (err, seq) => {
      if (seq !== probeSeqRef.current) return;
      setK8sCheck(null);
      setError(err);
    },
  });

  const saveK8s = useMutation({
    mutationFn: async (_sessionSeq: number) =>
      api.targets.create({
        headers: tenantHeaders(tenant),
        body: {
          name: name.trim(),
          type: "kubernetes",
          min_sandbox_level: "standard",
          labels: labels.labels,
          access_mode: "api",
          k8s_credential: k8sCredentialBody(k8sCred),
          ...(visibility.mode === "projects" ? { visibility } : {}),
        },
      }),
    onSuccess: async (created, sessionSeq) => {
      await queryClient.invalidateQueries({ queryKey: machineKeys.targetLists(tenant) });
      const savedCred = await api.targets
        .getK8sCredential({
          path: { target: created.id },
          headers: tenantHeaders(tenant),
        })
        .catch(() => null);
      const hasWarnings = (savedCred?.check.warnings?.length ?? 0) > 0;
      toast.add({
        type: hasWarnings ? "warning" : "success",
        title: t(hasWarnings ? "machines:wizard.savedWithWarnings" : "machines:wizard.saved"),
      });
      if (sessionSeq !== sessionSeqRef.current) return;
      resetAndClose();
      void navigate({
        to: "/t/$tenantSlug/targets/$targetId",
        params: { tenantSlug: tenant, targetId: created.id },
      });
    },
    onError: (err, sessionSeq) => {
      if (sessionSeq !== sessionSeqRef.current) return;
      const failedCheck = extractK8sCheckError(err);
      if (failedCheck) {
        setError(null);
        setK8sCheck(failedCheck);
        return;
      }
      setK8sCheck(null);
      setError(err);
      if (isApiError(err, "CONFLICT")) {
        nameInputRef.current?.focus();
      }
    },
  });

  const saving = createAgent.isPending || saveSandbox.isPending || saveK8s.isPending;
  const closeBlocked = sshInstalling || saving || issueToken.isPending;
  const busy = saving || testSandbox.isPending || testK8s.isPending;

  function resetAndClose() {
    const closingTargetId = targetRef.current?.id;
    if (closingTargetId) {
      void queryClient.invalidateQueries({ queryKey: machineKeys.targetLists(tenant) });
      void queryClient.invalidateQueries({ queryKey: machineKeys.target(tenant, closingTargetId) });
      void queryClient.invalidateQueries({ queryKey: machineKeys.nodes(tenant, closingTargetId) });
      void queryClient.invalidateQueries({ queryKey: machineKeys.allNodes(tenant) });
    }
    sessionSeqRef.current += 1;
    probeSeqRef.current += 1;
    targetRef.current = existing ?? null;
    setView(existing ? "install" : "configure");
    setType("docker");
    setAccessMode("agent");
    setInstallMethod("manual");
    setSshOpened(false);
    setSSHInstalling(false);
    setSandbox(emptySandboxInput);
    setSandboxApiKey("");
    setSandboxCheck(null);
    setK8sCred(emptyK8sCredential);
    setK8sCheck(null);
    setName("");
    setNameTouched(false);
    setLabelsText("");
    setVisibility({ mode: "tenant", project_ids: [] });
    setAdvancedOpen(false);
    setTarget(existing ?? null);
    setToken(null);
    setError(null);
    onOpenChange(false);
  }

  const configureDirty =
    view === "configure" &&
    (type !== "docker" ||
      accessMode !== "agent" ||
      name.trim() !== "" ||
      labelsText.trim() !== "" ||
      visibility.mode !== "tenant" ||
      visibility.project_ids.length > 0 ||
      sandboxApiKey.trim() !== "" ||
      isSandboxInputDirty(sandbox) ||
      isK8sCredentialDirty(k8sCred));
  const closeGuard = useDirtyGuard({
    dirty: configureDirty,
    onClose: resetAndClose,
    blocked: closeBlocked,
  });

  function close(next: boolean) {
    if (!next) {
      closeGuard.requestClose();
      return;
    }
    onOpenChange(true);
  }

  const sandboxCanTest =
    isDirectSandbox &&
    selectedSandboxOptionValid &&
    sandboxInputValid(
      sandbox,
      sandboxOptions.find(
        (option) => option.driver === sandbox.driver && option.hosting === sandbox.hosting,
      )?.meta,
    ) &&
    sandboxApiKey.trim() !== "" &&
    !busy;
  const sandboxCanSave =
    sandboxCanTest && !nameInvalid && labels.invalid.length === 0 && !visibilityInvalid;

  const k8sCanTest = isDirectK8s && k8sCredentialValid(k8sCred) && !busy;
  const k8sCanSave =
    k8sCanTest && !nameInvalid && labels.invalid.length === 0 && !visibilityInvalid;

  const agentCanCreate =
    !isDirectSingleScreen &&
    !nameInvalid &&
    labels.invalid.length === 0 &&
    !visibilityInvalid &&
    !busy;

  const canQuickSwitchRelay =
    isDirectSandbox &&
    sandbox.platformEntry === "direct" &&
    drivers.data?.relay_available === true &&
    drivers.data?.relay_selectable === true;

  const directCanTest = isDirectSandbox ? sandboxCanTest : k8sCanTest;
  const directTestPending = isDirectSandbox ? testSandbox.isPending : testK8s.isPending;
  const directCanSave = isDirectSandbox ? sandboxCanSave : k8sCanSave;
  const directSavePending = isDirectSandbox ? saveSandbox.isPending : saveK8s.isPending;
  const onDirectTest = () => {
    setError(null);
    if (isDirectSandbox) testSandbox.mutate(++probeSeqRef.current);
    else testK8s.mutate(++probeSeqRef.current);
  };
  const onDirectSave = () => {
    setError(null);
    if (isDirectSandbox) saveSandbox.mutate(sessionSeqRef.current);
    else saveK8s.mutate(sessionSeqRef.current);
  };

  const stepIndex = AGENT_STEPS.indexOf(view);

  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent
        className="max-h-[90dvh] overflow-y-auto sm:max-w-xl"
        showCloseButton={!closeBlocked}
      >
        <DialogHeader>
          <DialogTitle>
            {existing
              ? t("machines:wizard.addNode", { name: existing.name })
              : pool
                ? t("machines:pool.wizardTitle")
                : t("machines:wizard.title")}
          </DialogTitle>
        </DialogHeader>

        {!existing && !isDirectSingleScreen ? (
          <ol
            className="flex items-center gap-2 text-xs"
            aria-label={t("machines:wizard.progress")}
          >
            {AGENT_STEPS.map((s, i) => (
              <li
                key={s}
                aria-current={s === view ? "step" : undefined}
                className={cn(
                  "flex items-center gap-1.5",
                  i > stepIndex && "text-muted-foreground",
                )}
              >
                <span
                  className={cn(
                    "flex size-5 items-center justify-center rounded-full border text-xs tabular-nums",
                    i < stepIndex && "border-primary bg-primary text-primary-foreground",
                    i === stepIndex && "border-primary",
                  )}
                >
                  {i < stepIndex ? <CheckIcon className="size-3" /> : i + 1}
                </span>
                {t(`machines:wizard.steps.${s}.title`)}
                {i < AGENT_STEPS.length - 1 ? (
                  <span className="mx-1 h-px w-4 bg-border" aria-hidden />
                ) : null}
              </li>
            ))}
          </ol>
        ) : null}

        {error ? <ErrorAlert error={error} /> : null}

        {view === "configure" ? (
          <div className="flex flex-col gap-4">
            <ToggleGroup
              variant="outline"
              orientation="vertical"
              className="w-full"
              aria-label={t("machines:fields.type")}
              disabled={saving}
              value={[type]}
              onValueChange={(v) => {
                const next = v[0];
                if (
                  next === "docker" ||
                  next === "kubernetes" ||
                  next === "sandbox" ||
                  next === "ssh"
                ) {
                  handleTypeChange(next);
                }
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

            {pool ? (
              <p className="text-xs text-muted-foreground">{t("machines:pool.wizardHelp")}</p>
            ) : null}
            {type === "ssh" ? (
              <p className="text-xs text-muted-foreground">
                {t("machines:trustedHost.description")}
              </p>
            ) : null}

            {type === "kubernetes" && !pool ? (
              <Field>
                <FieldLabel>{t("machines:k8sApi.accessMode")}</FieldLabel>
                <ToggleGroup
                  variant="outline"
                  size="sm"
                  aria-label={t("machines:k8sApi.accessMode")}
                  disabled={saving}
                  value={[accessMode]}
                  onValueChange={(v) => {
                    if (v[0] === "agent" || v[0] === "api") handleAccessModeChange(v[0]);
                  }}
                >
                  {(["agent", "api"] as const).map((m) => (
                    <ToggleGroupItem key={m} value={m}>
                      {t(`machines:k8sApi.accessModes.${m}`)}
                    </ToggleGroupItem>
                  ))}
                </ToggleGroup>
                <FieldDescription>
                  {t(`machines:k8sApi.accessModeHelp.${accessMode}`)}
                </FieldDescription>
              </Field>
            ) : null}

            {type === "sandbox" || sandboxUnavailable
              ? drivers.data?.unsupported.map((d) => (
                  <p key={d.driver} role="alert">
                    {d.display_name || d.driver} {t("machines:sandbox.unsupported")}
                  </p>
                ))
              : null}
            {isDirectSandbox ? (
              drivers.isPending ? (
                <p role="status">{t("machines:sandbox.loading")}</p>
              ) : drivers.isError ? (
                <div className="flex flex-col items-start gap-2">
                  <ErrorAlert
                    error={drivers.error}
                    title={t("machines:sandbox.driversLoadError")}
                  />
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={isApiError(drivers.error, "PERMISSION_DENIED")}
                    onClick={() => void drivers.refetch()}
                  >
                    {t("common:actions.retry")}
                  </Button>
                </div>
              ) : sandboxUnavailable ? (
                <p className="text-xs text-muted-foreground">{t("machines:sandbox.noDriver")}</p>
              ) : (
                <LazyPanelBoundary
                  load={loadSandboxTargetFields}
                  fallback={<Skeleton className="h-40 w-full" />}
                  componentProps={{
                    drivers: driverList,
                    value: sandbox,
                    apiKey: sandboxApiKey,
                    disabled: saving,
                    onChange: handleSandboxChange,
                    onApiKeyChange: handleSandboxApiKeyChange,
                    onPlatformSelect: handleSandboxPlatformSelect,
                  }}
                />
              )
            ) : null}

            {!isDirectSandbox || selectedSandboxOptionValid ? (
              <Field data-invalid={Boolean(nameInvalid && nameTouched)}>
                <FieldLabel htmlFor="target-name">{t("machines:fields.name")}</FieldLabel>
                <Input
                  ref={nameInputRef}
                  id="target-name"
                  maxLength={100}
                  disabled={saving}
                  value={name}
                  onChange={(e) => {
                    setNameTouched(true);
                    setName(e.target.value);
                  }}
                />
              </Field>
            ) : null}

            {isDirectK8s ? (
              <LazyPanelBoundary
                load={loadK8sCredentialFields}
                fallback={<Skeleton className="h-48 w-full" />}
                componentProps={{
                  rbac: k8sRbac,
                  value: k8sCred,
                  disabled: saving,
                  onChange: handleK8sCredChange,
                }}
              />
            ) : null}

            {!isDirectSandbox || selectedSandboxOptionValid ? (
              <div className="flex flex-col gap-3 rounded-md border px-3 py-2">
                <button
                  type="button"
                  className="flex w-full items-center justify-between text-xs font-medium"
                  aria-expanded={advancedOpen}
                  onClick={() => setAdvancedOpen((v) => !v)}
                >
                  <span className="flex items-center gap-1.5">
                    {advancedOpen ? (
                      <ChevronDownIcon className="size-3.5" aria-hidden />
                    ) : (
                      <ChevronRightIcon className="size-3.5" aria-hidden />
                    )}
                    {t("machines:wizard.advanced")}
                  </span>
                  {advancedHasErrors ? (
                    <Badge variant="destructive">{t("machines:wizard.advancedHasErrors")}</Badge>
                  ) : null}
                </button>
                {advancedOpen ? (
                  <div className="flex flex-col gap-4 border-t pt-3">
                    {isDirectSandbox ? (
                      <LazyPanelBoundary
                        load={loadSandboxAdvancedFields}
                        fallback={<Skeleton className="h-32 w-full" />}
                        componentProps={{
                          value: sandbox,
                          relayAvailable: drivers.data?.relay_available ?? false,
                          relaySelectable: drivers.data?.relay_selectable ?? false,
                          disabled: saving,
                          onChange: handleSandboxChange,
                        }}
                      />
                    ) : null}
                    <FieldGroup>
                      <Field data-invalid={labels.invalid.length > 0}>
                        <FieldLabel htmlFor="target-labels">
                          {t("machines:fields.labels")}
                        </FieldLabel>
                        <Textarea
                          id="target-labels"
                          rows={2}
                          disabled={saving}
                          placeholder="env=prod, zone=sh-a"
                          value={labelsText}
                          onChange={(e) => setLabelsText(e.target.value)}
                        />
                        <FieldDescription>{t("machines:labelsHelp")}</FieldDescription>
                        {labels.invalid.length > 0 ? (
                          <FieldError>
                            {t("machines:validation.labels", {
                              items: labels.invalid.join(", "),
                            })}
                          </FieldError>
                        ) : null}
                      </Field>
                    </FieldGroup>
                    {pool ? null : (
                      <LazyPanelBoundary
                        load={loadVisibilityEditor}
                        fallback={<Skeleton className="h-24 w-full" />}
                        componentProps={{
                          tenant,
                          value: visibility,
                          disabled: saving,
                          onChange: setVisibility,
                        }}
                      />
                    )}
                  </div>
                ) : null}
              </div>
            ) : null}

            {isDirectSandbox && sandboxCheck ? (
              <LazyPanelBoundary
                load={loadSandboxCheckResult}
                fallback={<Skeleton className="h-16 w-full" />}
                componentProps={{
                  check: sandboxCheck,
                  selfHostedTrafficNote:
                    (sandbox.schema?.uses_traffic_url ?? usesSandboxTrafficUrl(sandbox.driver)) &&
                    sandbox.hosting === "self-hosted",
                  onSwitchToRelay:
                    canQuickSwitchRelay && !saving
                      ? () => handleSandboxChange({ ...sandbox, platformEntry: "relay" })
                      : undefined,
                }}
              />
            ) : null}

            {isDirectK8s && k8sCheck ? (
              <LazyPanelBoundary
                load={loadK8sCheckResult}
                fallback={<Skeleton className="h-16 w-full" />}
                componentProps={{ check: k8sCheck }}
              />
            ) : null}
          </div>
        ) : null}

        {view === "install" && !existing && target ? (
          <p className="rounded-md border bg-muted/30 px-3 py-2 text-xs text-muted-foreground">
            {t("machines:wizard.createdSummary", {
              name: target.name,
              type: t(`machines:types.${target.type}`),
              visibility:
                target.visibility === "projects"
                  ? t("machines:wizard.visibilityProjectsCount", {
                      count: target.project_ids.length,
                    })
                  : t("machines:visibility.tenant"),
            })}
          </p>
        ) : null}

        {view === "install" && kind === "ssh" && target ? (
          <>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("machines:sshInstall.method")}
              disabled={sshInstalling}
              value={[installMethod]}
              onValueChange={(values) => {
                if (values[0] === "manual" || values[0] === "ssh") {
                  setInstallMethod(values[0]);
                  if (values[0] === "ssh") setSshOpened(true);
                }
              }}
            >
              <ToggleGroupItem value="manual">{t("machines:sshInstall.manual")}</ToggleGroupItem>
              <ToggleGroupItem value="ssh">{t("machines:sshInstall.ssh")}</ToggleGroupItem>
            </ToggleGroup>
            {sshOpened ? (
              <div hidden={installMethod !== "ssh"}>
                <LazyPanelBoundary
                  key={`${tenant}:${target.id}`}
                  load={loadSSHInstallForm}
                  fallback={<Skeleton className="h-64 w-full" />}
                  componentProps={{
                    tenant,
                    targetId: target.id,
                    active: installMethod === "ssh",
                    onBusyChange: setSSHInstalling,
                  }}
                />
              </div>
            ) : null}
          </>
        ) : null}

        {view === "install" && (kind !== "ssh" || installMethod === "manual") ? (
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
                <CopyButton
                  value={token.install_command}
                  showLabel
                  variant="outline"
                  size="sm"
                  className="self-start"
                />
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
              <Button
                disabled={!target || issueToken.isPending || createAgent.isPending}
                onClick={() => {
                  if (!target) return;
                  setError(null);
                  issueToken.mutate({ sessionSeq: sessionSeqRef.current, targetId: target.id });
                }}
              >
                {issueToken.isPending || createAgent.isPending ? (
                  <Spinner data-icon="inline-start" />
                ) : null}
                {t("machines:wizard.issue")}
              </Button>
            </div>
          )
        ) : null}

        <DialogFooter>
          {view === "configure" && isDirectSingleScreen ? (
            <>
              <Button variant="outline" disabled={!directCanTest} onClick={onDirectTest}>
                {directTestPending ? <Spinner data-icon="inline-start" /> : null}
                {t("machines:wizard.testOnly")}
              </Button>
              <Button disabled={!directCanSave} onClick={onDirectSave}>
                {directSavePending ? <Spinner data-icon="inline-start" /> : null}
                {t("machines:wizard.testAndSave")}
              </Button>
            </>
          ) : null}

          {view === "configure" && !isDirectSingleScreen ? (
            <Button
              disabled={!agentCanCreate}
              onClick={() => {
                setError(null);
                createAgent.mutate(sessionSeqRef.current);
              }}
            >
              {createAgent.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("machines:wizard.create")}
            </Button>
          ) : null}

          {view === "install" ? (
            ready && target && !existing ? (
              <Button
                disabled={closeBlocked}
                onClick={() => {
                  resetAndClose();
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
                disabled={closeBlocked}
                onClick={() => close(false)}
              >
                {ready ? t("common:actions.done") : t("machines:wizard.later")}
              </Button>
            )
          ) : null}
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...closeGuard.confirmProps} />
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
