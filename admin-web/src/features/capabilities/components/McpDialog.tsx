import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ChevronDownIcon, ChevronUpIcon, SparklesIcon } from "lucide-react";
import { type ClipboardEvent, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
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
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { capKeys, mcpQuery } from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import {
  CapabilityDiscoverSection,
  type CustomMcpPrefill,
} from "~/features/capabilities/components/CapabilityDiscoverSection";
import { McpPasteManyDialog } from "~/features/capabilities/components/McpPasteManyDialog";
import {
  legacyPlaintextKey,
  ValueRows,
  type ValueRef,
} from "~/features/capabilities/components/ValueRows";
import {
  CAPABILITY_DESCRIPTION_MAX,
  CAPABILITY_NAME_RE,
  valueRowsValid,
} from "~/features/capabilities/limits";
import {
  canEditAsSingleLine,
  detectPackageInstall,
  formatCommandLine,
  formatMcpJson,
  type ParsedMcpServer,
  parseMcpJson,
  recordToValueRefs,
  splitCommandLine,
} from "~/features/capabilities/mcpPaste";
import { detectSensitiveCredential, filterMcpSecrets } from "~/features/capabilities/secretFilter";
import { secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Mcp = components["schemas"]["McpServer"];
type Install = { type: "npm" | "pypi"; package: string; version: string };
type ViewMode = "form" | "json" | "market";
const NO_INSTALL = "__none__";

function sameOriginUrl(a: string | undefined, b: string | undefined): boolean {
  if (!a || !b) return false;
  try {
    return new URL(a).origin === new URL(b).origin;
  } catch {
    return false;
  }
}

type ResolvedDraft = {
  name: string;
  description: string;
  kind: "stdio" | "remote";
  command: string;
  argsText: string;
  env: ValueRef[];
  install: Install | null;
  url: string;
  transport: "streamable_http" | "sse";
  deliveryMode: "direct" | "gateway";
  headers: ValueRef[];
  agents: AgentKind[];
  mode: "default" | "optional";
};

type McpDialogProps = {
  tenant: string;
  projectId?: string;
  initial: Mcp | null;
  prefill?: CustomMcpPrefill | null;
  onClose: () => void;
  onCreated?: (m: Mcp) => void;
};

export function McpDialog({
  tenant,
  projectId,
  initial,
  prefill,
  onClose,
  onCreated,
}: McpDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const scope = projectId ? "project" : "tenant";
  const nameRef = useRef<HTMLInputElement>(null);
  const descRef = useRef<HTMLInputElement>(null);

  const secrets = useQuery(
    secretsQuery(tenant, projectId ? { project_id: projectId } : { scope: "tenant" }),
  );
  const [pasteMany, setPasteMany] = useState<ParsedMcpServer[] | null>(null);
  const existingMcps = useQuery({
    ...mcpQuery(tenant, projectId),
    enabled: pasteMany !== null,
  });

  const [viewMode, setViewMode] = useState<ViewMode>("form");
  const [name, setName] = useState(initial?.name ?? prefill?.name ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [kind, setKind] = useState<"stdio" | "remote">(initial?.kind ?? prefill?.kind ?? "stdio");
  const [command, setCommand] = useState(initial?.stdio?.command ?? prefill?.command ?? "");
  const [argsText, setArgsText] = useState(
    (initial?.stdio?.args ?? prefill?.args ?? []).join("\n"),
  );
  const [advancedArgs, setAdvancedArgs] = useState<boolean>(
    Boolean(initial) || !canEditAsSingleLine(prefill?.args ?? []),
  );
  const [cmdLine, setCmdLine] = useState(() => {
    if (initial?.stdio) {
      return formatCommandLine(initial.stdio.command, initial.stdio.args ?? []);
    }
    if (prefill?.kind === "stdio" && prefill.command) {
      return formatCommandLine(prefill.command, prefill.args ?? []);
    }
    return "";
  });
  const [cmdLineError, setCmdLineError] = useState<"unclosed_quote" | "shell_operator" | null>(
    null,
  );
  const [env, setEnv] = useState<ValueRef[]>(initial?.stdio?.env ?? []);
  const [install, setInstall] = useState<Install | null>(
    (initial?.stdio?.install as Install | undefined) ?? null,
  );
  const [url, setUrl] = useState(initial?.remote?.url ?? prefill?.url ?? "");
  const [transport, setTransport] = useState<"streamable_http" | "sse">(
    initial?.remote?.transport ?? prefill?.transport ?? "streamable_http",
  );
  const [deliveryMode, setDeliveryMode] = useState<"direct" | "gateway">(
    initial ? (initial.delivery_mode ?? "direct") : "gateway",
  );
  const [headers, setHeaders] = useState<ValueRef[]>(initial?.remote?.headers ?? []);
  const [agents, setAgents] = useState<AgentKind[]>(
    (initial?.applicable_agents as AgentKind[] | undefined) ?? [],
  );
  const [mode, setMode] = useState<"default" | "optional">("default");
  const [jsonText, setJsonText] = useState("");
  const [jsonBaseline, setJsonBaseline] = useState("");
  const [jsonError, setJsonError] = useState<string | null>(null);
  const [jsonManyHint, setJsonManyHint] = useState<ParsedMcpServer[] | null>(null);
  const [error, setError] = useState<unknown>(null);

  const legacyKeysForOrigin = (targetUrl: string): Set<string> => {
    const s = new Set<string>();
    if (sameOriginUrl(initial?.remote?.url, targetUrl)) {
      for (const h of initial?.remote?.headers ?? []) {
        if (!h.secret_id && h.value) s.add(legacyPlaintextKey(h.name, h.value));
      }
    }
    return s;
  };
  const legacyPlaintextKeys = legacyKeysForOrigin(url);

  const secretOptions = (() => {
    const allowed = filterMcpSecrets(secrets.data?.items, { scope, projectId });
    const byId = new Map(allowed.map((s) => [s.id, { id: s.id, name: s.name }]));
    // 保留编辑态已引用的历史密钥标签，避免筛选收紧后下拉显示为空。
    const referencedIds = new Set<string>();
    for (const r of [...(initial?.stdio?.env ?? []), ...(initial?.remote?.headers ?? [])]) {
      if (r.secret_id) referencedIds.add(r.secret_id);
    }
    for (const s of secrets.data?.items ?? []) {
      if (referencedIds.has(s.id) && !byId.has(s.id)) {
        byId.set(s.id, { id: s.id, name: s.name });
      }
    }
    return [...byId.values()];
  })();

  const secretNamesById = new Map<string, string>();
  const secretsByName = new Map<string, string[]>();
  const secretNameCounts = new Map<string, number>();
  const secretIds = new Set<string>();
  for (const s of secretOptions) {
    secretNamesById.set(s.id, s.name);
    secretIds.add(s.id);
    const arr = secretsByName.get(s.name) ?? [];
    arr.push(s.id);
    secretsByName.set(s.name, arr);
    secretNameCounts.set(s.name, arr.length);
  }

  const existingNames = new Set<string>();
  for (const m of existingMcps.data?.items ?? []) {
    if (projectId ? m.scope === "project" && m.project_id === projectId : m.scope === "tenant") {
      existingNames.add(m.name);
    }
  }

  const parseCreateArgs = (text: string) =>
    text
      .split("\n")
      .map((a) => a.trim())
      .filter(Boolean);

  const effectiveArgs = initial
    ? argsText === ""
      ? []
      : argsText.split("\n")
    : parseCreateArgs(argsText);

  const canUseSingleLine = canEditAsSingleLine(effectiveArgs);

  const detectedInstall =
    kind === "stdio" && !install ? detectPackageInstall(command, effectiveArgs) : null;

  const draftSignature = JSON.stringify([
    name,
    description,
    kind,
    command,
    argsText,
    env,
    install,
    url,
    transport,
    deliveryMode,
    headers,
    agents,
    mode,
  ]);
  // 初始化后的快照作为未保存修改的基线；切到 JSON 视图未做改动不视为脏数据。
  const [baselineSignature] = useState(draftSignature);
  const isDirty =
    draftSignature !== baselineSignature || (viewMode === "json" && jsonText !== jsonBaseline);

  const hasBlockedCreds = (
    draftKind: "stdio" | "remote",
    draftUrl: string,
    draftHeaders: ValueRef[],
    draftEnv: ValueRef[],
  ) => {
    if (draftKind === "remote") {
      const legacy = legacyKeysForOrigin(draftUrl);
      return draftHeaders.some(
        (h) =>
          !h.secret_id &&
          Boolean(h.value) &&
          detectSensitiveCredential(h.name, h.value ?? "", "header") === "block" &&
          !legacy.has(legacyPlaintextKey(h.name, h.value ?? "")),
      );
    }
    return draftEnv.some(
      (e) =>
        !e.secret_id &&
        Boolean(e.value) &&
        detectSensitiveCredential(e.name, e.value ?? "", "env") === "block",
    );
  };

  const draftValid = (d: ResolvedDraft, hasCmdErr: boolean) =>
    CAPABILITY_NAME_RE.test(d.name.trim()) &&
    d.description.length <= CAPABILITY_DESCRIPTION_MAX &&
    !hasBlockedCreds(d.kind, d.url, d.headers, d.env) &&
    (d.kind === "stdio"
      ? !hasCmdErr &&
        d.command.trim() !== "" &&
        valueRowsValid(d.env, "env") &&
        (!d.install || (d.install.package.trim() !== "" && d.install.version.trim() !== ""))
      : /^https:\/\/\S+$/.test(d.url) &&
        !d.url.includes("#") &&
        d.url.length <= 512 &&
        valueRowsValid(d.headers, "header"));

  const currentDraft: ResolvedDraft = {
    name,
    description,
    kind,
    command,
    argsText,
    env,
    install,
    url,
    transport,
    deliveryMode,
    headers,
    agents,
    mode,
  };

  const valid =
    viewMode === "json"
      ? jsonText.trim() !== ""
      : draftValid(currentDraft, !advancedArgs && Boolean(cmdLineError));

  const parseServerIntoDraft = (
    server: ParsedMcpServer,
  ): { ok: true; draft: ResolvedDraft } | { ok: false; error: string } => {
    if (initial && server.kind !== initial.kind) {
      return { ok: false, error: t("capabilities:mcp.jsonKindImmutable") };
    }
    const envRes = recordToValueRefs(server.env, secretsByName, secretIds);
    const headerRes = recordToValueRefs(server.headers, secretsByName, secretIds);
    const unresolved = [...envRes.unresolvedSecretNames, ...headerRes.unresolvedSecretNames];
    if (unresolved.length > 0) {
      return {
        ok: false,
        error: t("capabilities:mcp.pasteMany.unresolvedSecret", { names: unresolved.join(", ") }),
      };
    }
    const ambiguous = [...envRes.ambiguousSecretNames, ...headerRes.ambiguousSecretNames];
    if (ambiguous.length > 0) {
      return {
        ok: false,
        error: t("capabilities:mcp.pasteMany.ambiguousSecret", { names: ambiguous.join(", ") }),
      };
    }
    const nextArgs = server.args ?? [];
    const nextDraft: ResolvedDraft = {
      ...currentDraft,
      name: initial ? initial.name : server.name || currentDraft.name,
      kind: initial ? initial.kind : server.kind,
      command: server.kind === "stdio" ? (server.command ?? "") : currentDraft.command,
      argsText: server.kind === "stdio" ? nextArgs.join("\n") : currentDraft.argsText,
      env: server.kind === "stdio" ? envRes.rows : currentDraft.env,
      url: server.kind === "remote" ? (server.url ?? "") : currentDraft.url,
      transport:
        server.kind === "remote" ? (server.transport ?? "streamable_http") : currentDraft.transport,
      headers: server.kind === "remote" ? headerRes.rows : currentDraft.headers,
    };
    return { ok: true, draft: nextDraft };
  };

  const applyDraft = (d: ResolvedDraft) => {
    setName(d.name);
    setKind(d.kind);
    setCommand(d.command);
    setArgsText(d.argsText);
    const argsList = d.argsText === "" ? [] : d.argsText.split("\n");
    setCmdLineError(null);
    if (!canEditAsSingleLine(argsList)) {
      setAdvancedArgs(true);
    } else {
      setCmdLine(formatCommandLine(d.command, argsList));
    }
    setEnv(d.env);
    setUrl(d.url);
    setTransport(d.transport);
    setHeaders(d.headers);
  };

  const resolveJsonDraft = ():
    | { ok: true; draft: ResolvedDraft }
    | { ok: false; error: string } => {
    setJsonManyHint(null);
    const parsed = parseMcpJson(jsonText);
    if (!parsed || parsed.length === 0) {
      return { ok: false, error: t("capabilities:mcp.jsonInvalid") };
    }
    if (parsed.length > 1) {
      if (!initial) setJsonManyHint(parsed);
      return { ok: false, error: t("capabilities:mcp.jsonSingleOnly", { count: parsed.length }) };
    }
    return parseServerIntoDraft(parsed[0]!);
  };

  const switchViewMode = (next: ViewMode) => {
    if (next === viewMode) return;
    if (next === "json") {
      setJsonError(null);
      setJsonManyHint(null);
      const formatted = formatMcpJson({
        name,
        kind,
        command,
        args: effectiveArgs,
        env,
        url,
        transport,
        headers,
        secretNamesById,
        secretNameCounts,
      });
      setJsonText(formatted);
      setJsonBaseline(formatted);
      setViewMode("json");
      return;
    }
    if (viewMode === "json") {
      const res = resolveJsonDraft();
      if (!res.ok) {
        setJsonError(res.error);
        return;
      }
      setJsonError(null);
      applyDraft(res.draft);
    }
    setViewMode(next);
  };

  const handlePaste = (e: ClipboardEvent<HTMLDivElement>) => {
    if (viewMode !== "form") return;
    const target = e.target as HTMLElement | null;
    if (target?.dataset.mcpJson === "true") return;
    const text = e.clipboardData?.getData("text/plain") ?? "";
    if (!text.includes("{")) return;
    const parsed = parseMcpJson(text);
    if (!parsed || parsed.length === 0) return;
    e.preventDefault();
    if (parsed.length > 1) {
      if (initial) {
        toast.add({
          type: "error",
          title: t("capabilities:mcp.jsonSingleOnly", { count: parsed.length }),
        });
        return;
      }
      setPasteMany(parsed);
      return;
    }
    const res = parseServerIntoDraft(parsed[0]!);
    if (!res.ok) {
      toast.add({ type: "error", title: res.error });
      return;
    }
    applyDraft(res.draft);
    toast.add({ type: "success", title: t("capabilities:mcp.pasteFilled") });
  };

  const save = useApiMutation({
    mutationFn: (override?: ResolvedDraft) => {
      const d = override ?? currentDraft;
      if (initial) {
        const descriptionChanged = d.description !== (initial.description ?? "");
        const initialAgents = (initial.applicable_agents as AgentKind[] | undefined) ?? [];
        const agentsChanged =
          d.agents.length !== initialAgents.length ||
          [...d.agents].sort().join("\0") !== [...initialAgents].sort().join("\0");

        const initialArgs = initial.stdio?.args ?? [];
        const initialArgsText = initialArgs.join("\n");
        const argsChanged = d.argsText !== initialArgsText;
        const stdioConfigChanged =
          d.kind === "stdio" &&
          (d.command !== (initial.stdio?.command ?? "") ||
            argsChanged ||
            JSON.stringify(d.env) !== JSON.stringify(initial.stdio?.env ?? []) ||
            JSON.stringify(d.install ?? null) !== JSON.stringify(initial.stdio?.install ?? null));
        // 编辑已有 stdio 参数时保留每行空串与前后空白，避免改动某行时误改兄弟参数。
        const editedArgs = d.argsText === "" ? [] : d.argsText.split("\n");
        const patchStdio = stdioConfigChanged
          ? {
              command: d.command.trim(),
              args: argsChanged ? editedArgs : initialArgs,
              env: d.env,
              install: d.install ?? undefined,
            }
          : undefined;

        const initialDeliveryMode = initial.delivery_mode ?? "direct";
        const modeChanged = d.kind === "remote" && d.deliveryMode !== initialDeliveryMode;
        const remoteConfigChanged =
          d.kind === "remote" &&
          (d.url !== (initial.remote?.url ?? "") ||
            d.transport !== (initial.remote?.transport ?? "streamable_http") ||
            JSON.stringify(d.headers) !== JSON.stringify(initial.remote?.headers ?? []) ||
            modeChanged);

        if (modeChanged && d.deliveryMode === "gateway") {
          const gatewayRemote = { url: d.url, transport: d.transport, headers: d.headers };
          return api.mcpServers.updateGateway({
            path: { mcp_server: initial.id },
            body: {
              ...(descriptionChanged ? { description: d.description } : {}),
              remote: gatewayRemote,
              expected_config_version: initial.config_version,
              ...(agentsChanged ? { applicable_agents: d.agents } : {}),
            },
          });
        }
        // 配置变更走带乐观锁的 /config（旧控制面 404，防滚动升级静默丢弃版本校验）；未切模式时省略 delivery_mode 保留原值。
        const patchRemote = remoteConfigChanged
          ? { url: d.url, transport: d.transport, headers: d.headers }
          : undefined;
        if (stdioConfigChanged || remoteConfigChanged) {
          return api.mcpServers.updateConfig({
            path: { mcp_server: initial.id },
            body: {
              expected_config_version: initial.config_version,
              ...(descriptionChanged ? { description: d.description } : {}),
              ...(patchStdio ? { stdio: patchStdio } : {}),
              ...(patchRemote ? { remote: patchRemote } : {}),
              ...(modeChanged ? { delivery_mode: "direct" as const } : {}),
              ...(agentsChanged ? { applicable_agents: d.agents } : {}),
            },
          });
        }
        return api.mcpServers.update({
          path: { mcp_server: initial.id },
          body: {
            ...(descriptionChanged ? { description: d.description } : {}),
            ...(agentsChanged ? { applicable_agents: d.agents } : {}),
          },
        });
      }
      const stdio =
        d.kind === "stdio"
          ? {
              command: d.command.trim(),
              args: parseCreateArgs(d.argsText),
              env: d.env,
              install: d.install ?? undefined,
            }
          : undefined;
      if (d.kind === "remote" && d.deliveryMode === "gateway") {
        const gatewayRemote = { url: d.url, transport: d.transport, headers: d.headers };
        return api.mcpServers.createGateway({
          body: {
            scope,
            project_id: projectId,
            name: d.name.trim(),
            description: d.description,
            remote: gatewayRemote,
            applicable_agents: d.agents,
            mode: d.mode,
          },
        });
      }
      const directRemote =
        d.kind === "remote"
          ? { url: d.url, transport: d.transport, headers: d.headers }
          : undefined;
      return api.mcpServers.create({
        body: {
          scope,
          project_id: projectId,
          name: d.name.trim(),
          description: d.description,
          kind: d.kind,
          stdio,
          remote: directRemote,
          applicable_agents: d.agents,
          mode: d.mode,
        },
      });
    },
    invalidate: [capKeys.all(tenant)],
    success: initial ? t("capabilities:mcp.updated") : t("capabilities:mcp.created"),
    onSuccess: (m) => {
      onClose();
      onCreated?.(m);
    },
  });

  const closeGuard = useDirtyGuard({
    dirty: isDirty,
    onClose,
    blocked: save.isPending,
  });

  if (pasteMany) {
    return (
      <McpPasteManyDialog
        tenant={tenant}
        projectId={projectId}
        servers={pasteMany}
        existingNames={existingNames}
        loadingExisting={existingMcps.isLoading}
        secrets={secretOptions}
        onClose={() => setPasteMany(null)}
        onDone={() => {
          setPasteMany(null);
          onClose();
        }}
      />
    );
  }

  const handleSave = () => {
    setError(null);
    if (viewMode === "json") {
      const res = resolveJsonDraft();
      if (!res.ok) {
        setJsonError(res.error);
        return;
      }
      setJsonError(null);
      if (hasBlockedCreds(res.draft.kind, res.draft.url, res.draft.headers, res.draft.env)) {
        applyDraft(res.draft);
        setViewMode("form");
        toast.add({
          type: "info",
          title: t("capabilities:mcp.switchedForSecrets"),
        });
        return;
      }
      if (!draftValid(res.draft, false)) {
        setJsonError(t("capabilities:mcp.jsonValidationFailed"));
        return;
      }
      applyDraft(res.draft);
      save.mutate(res.draft, { onError: setError });
      return;
    }
    save.mutate(undefined, { onError: setError });
  };

  return (
    <Dialog open onOpenChange={closeGuard.onOpenChange}>
      <DialogContent
        className="sm:max-w-2xl"
        initialFocus={initial ? descRef : nameRef}
        onPaste={handlePaste}
      >
        <DialogHeader className="flex-row items-center justify-between gap-3 pr-8">
          <DialogTitle>
            {initial
              ? t("capabilities:mcp.edit", { name: initial.name })
              : t("capabilities:mcp.create")}
          </DialogTitle>
          <ToggleGroup
            variant="outline"
            size="sm"
            aria-label={t("capabilities:mcp.viewMode")}
            value={[viewMode]}
            onValueChange={(v) => {
              if (v[0]) switchViewMode(v[0] as ViewMode);
            }}
          >
            <ToggleGroupItem value="form">{t("capabilities:mcp.views.form")}</ToggleGroupItem>
            <ToggleGroupItem value="json">{t("capabilities:mcp.views.json")}</ToggleGroupItem>
            {!initial ? (
              <ToggleGroupItem value="market">{t("capabilities:mcp.views.market")}</ToggleGroupItem>
            ) : null}
          </ToggleGroup>
        </DialogHeader>

        {viewMode === "market" ? (
          <CapabilityDiscoverSection
            tenant={tenant}
            projectId={projectId}
            kind="mcp"
            compact
            onInstalled={onClose}
            onAddCustomMcp={(c) => {
              setName(c.name);
              setKind("remote");
              setUrl(c.url ?? "");
              setTransport(c.transport ?? "streamable_http");
              setDeliveryMode("gateway");
              setViewMode("form");
            }}
          />
        ) : viewMode === "json" ? (
          <div className="flex max-h-[65vh] flex-col gap-4 overflow-y-auto pr-1">
            {error ? <ErrorAlert error={error} /> : null}
            {jsonError ? (
              <Alert variant="destructive">
                <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
                  <span>{jsonError}</span>
                  {jsonManyHint ? (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      onClick={() => setPasteMany(jsonManyHint)}
                    >
                      {t("capabilities:mcp.pasteMany.openFromJson", { count: jsonManyHint.length })}
                    </Button>
                  ) : null}
                </AlertDescription>
              </Alert>
            ) : null}
            <Field>
              <FieldLabel htmlFor="mcp-json-editor">{t("capabilities:mcp.jsonLabel")}</FieldLabel>
              <Textarea
                id="mcp-json-editor"
                data-mcp-json="true"
                rows={12}
                className="font-mono text-xs"
                value={jsonText}
                onChange={(e) => {
                  setJsonText(e.target.value);
                  setJsonError(null);
                  setJsonManyHint(null);
                }}
              />
              <FieldDescription>{t("capabilities:mcp.jsonHelp")}</FieldDescription>
            </Field>
            <AgentPicker
              tenant={tenant}
              capability="mcp"
              idPrefix="mcp-agent-json"
              value={agents}
              onChange={setAgents}
            />
          </div>
        ) : (
          <div className="max-h-[65vh] overflow-y-auto pr-1">
            <FieldGroup>
              {error ? <ErrorAlert error={error} /> : null}
              {!initial ? (
                <p className="text-xs text-muted-foreground">{t("capabilities:mcp.pasteHint")}</p>
              ) : null}
              <div className="grid gap-3 sm:grid-cols-2">
                <Field>
                  <FieldLabel htmlFor="mcp-name">{t("capabilities:fields.name")}</FieldLabel>
                  <Input
                    ref={nameRef}
                    id="mcp-name"
                    className="font-mono"
                    disabled={Boolean(initial)}
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="mcp-description">
                    {t("capabilities:fields.description")}
                  </FieldLabel>
                  <Input
                    ref={descRef}
                    id="mcp-description"
                    maxLength={CAPABILITY_DESCRIPTION_MAX}
                    value={description}
                    onChange={(e) => setDescription(e.target.value)}
                  />
                </Field>
              </div>
              <Field>
                <FieldLabel>{t("capabilities:mcp.kind")}</FieldLabel>
                <ToggleGroup
                  variant="outline"
                  size="sm"
                  aria-label={t("capabilities:mcp.kind")}
                  disabled={Boolean(initial)}
                  value={[kind]}
                  onValueChange={(v) => v[0] && setKind(v[0] as "stdio" | "remote")}
                >
                  <ToggleGroupItem value="stdio">
                    {t("capabilities:mcp.kinds.stdio")}
                  </ToggleGroupItem>
                  <ToggleGroupItem value="remote">
                    {t("capabilities:mcp.kinds.remote")}
                  </ToggleGroupItem>
                </ToggleGroup>
              </Field>
              {kind === "stdio" ? (
                <>
                  {!advancedArgs ? (
                    <Field data-invalid={Boolean(cmdLineError)}>
                      <div className="flex items-center justify-between gap-2">
                        <FieldLabel htmlFor="mcp-command">
                          {t("capabilities:mcp.command")}
                        </FieldLabel>
                        <button
                          type="button"
                          className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
                          onClick={() => {
                            setCmdLineError(null);
                            setAdvancedArgs(true);
                          }}
                        >
                          <ChevronDownIcon className="size-3.5" />
                          {t("capabilities:mcp.expandArgs")}
                        </button>
                      </div>
                      <Input
                        id="mcp-command"
                        className="font-mono"
                        placeholder="npx -y @acme/mcp@1.2.3"
                        value={cmdLine}
                        onChange={(e) => {
                          const next = e.target.value;
                          setCmdLine(next);
                          const split = splitCommandLine(next);
                          if (split.ok) {
                            setCmdLineError(null);
                            setCommand(split.command);
                            setArgsText(split.args.join("\n"));
                          } else {
                            setCmdLineError(split.reason);
                          }
                        }}
                      />
                      <FieldDescription>{t("capabilities:mcp.commandLineHelp")}</FieldDescription>
                      {cmdLineError ? (
                        <FieldError>
                          {t(`capabilities:mcp.commandLineErrors.${cmdLineError}`)}
                        </FieldError>
                      ) : null}
                    </Field>
                  ) : (
                    <>
                      <Field>
                        <div className="flex items-center justify-between gap-2">
                          <FieldLabel htmlFor="mcp-command">
                            {t("capabilities:mcp.command")}
                          </FieldLabel>
                          {canUseSingleLine ? (
                            <button
                              type="button"
                              className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
                              onClick={() => {
                                setCmdLine(formatCommandLine(command, effectiveArgs));
                                setCmdLineError(null);
                                setAdvancedArgs(false);
                              }}
                            >
                              <ChevronUpIcon className="size-3.5" />
                              {t("capabilities:mcp.collapseArgs")}
                            </button>
                          ) : null}
                        </div>
                        <Input
                          id="mcp-command"
                          className="font-mono"
                          placeholder="npx"
                          value={command}
                          onChange={(e) => setCommand(e.target.value)}
                          onPaste={(e) => {
                            if (initial || argsText.trim() !== "") return;
                            const pasted = e.clipboardData?.getData("text/plain") ?? "";
                            if (!/\s/.test(pasted.trim()) || pasted.includes("{")) return;
                            const split = splitCommandLine(pasted);
                            if (split.ok && split.args.length > 0) {
                              e.preventDefault();
                              setCommand(split.command);
                              setArgsText(split.args.join("\n"));
                            }
                          }}
                        />
                      </Field>
                      <Field>
                        <FieldLabel htmlFor="mcp-args">{t("capabilities:mcp.args")}</FieldLabel>
                        <Textarea
                          id="mcp-args"
                          rows={3}
                          className="font-mono"
                          placeholder={"-y\n@acme/mcp@1.2.3"}
                          value={argsText}
                          onChange={(e) => setArgsText(e.target.value)}
                        />
                        <FieldDescription>{t("capabilities:mcp.argsHelp")}</FieldDescription>
                      </Field>
                    </>
                  )}
                  {detectedInstall ? (
                    <button
                      type="button"
                      className="inline-flex w-fit items-center gap-1.5 rounded-md border bg-muted/40 px-2.5 py-1 text-xs text-foreground hover:bg-muted"
                      onClick={() => setInstall(detectedInstall)}
                    >
                      <SparklesIcon className="size-3.5 text-primary" />
                      {t("capabilities:mcp.detectedInstallHint", {
                        type: detectedInstall.type === "npm" ? "npm" : "PyPI",
                        pkg: detectedInstall.package,
                        version: detectedInstall.version,
                      })}
                    </button>
                  ) : null}
                  <Field>
                    <FieldLabel>{t("capabilities:mcp.install")}</FieldLabel>
                    <div className="flex flex-wrap gap-2">
                      <OptionSelect
                        className="w-auto min-w-28"
                        label={t("capabilities:mcp.installType")}
                        value={install?.type ?? NO_INSTALL}
                        options={[
                          { value: NO_INSTALL, label: t("capabilities:mcp.noInstall") },
                          { value: "npm", label: "npm" },
                          { value: "pypi", label: "PyPI" },
                        ]}
                        onChange={(v) =>
                          setInstall(
                            v === NO_INSTALL
                              ? null
                              : {
                                  type: v as Install["type"],
                                  package: install?.package ?? "",
                                  version: install?.version ?? "",
                                },
                          )
                        }
                      />
                      {install ? (
                        <>
                          <Input
                            aria-label={t("capabilities:mcp.package")}
                            className="w-56 font-mono"
                            placeholder="@acme/mcp"
                            value={install.package}
                            onChange={(e) => setInstall({ ...install, package: e.target.value })}
                          />
                          <Input
                            aria-label={t("capabilities:mcp.version")}
                            className="w-28 font-mono"
                            placeholder="1.2.3"
                            value={install.version}
                            onChange={(e) => setInstall({ ...install, version: e.target.value })}
                          />
                        </>
                      ) : null}
                    </div>
                    <FieldDescription>{t("capabilities:mcp.installHelp")}</FieldDescription>
                  </Field>
                  <Field>
                    <FieldLabel>{t("capabilities:mcp.env")}</FieldLabel>
                    <ValueRows
                      label={t("capabilities:mcp.env")}
                      rows={env}
                      onChange={setEnv}
                      secrets={secretOptions}
                      namePlaceholder="API_TOKEN"
                      tenant={tenant}
                      projectId={projectId}
                      serverName={name}
                      fieldKind="env"
                    />
                  </Field>
                </>
              ) : (
                <>
                  <div className="grid gap-3 sm:grid-cols-[1fr_auto]">
                    <Field>
                      <FieldLabel htmlFor="mcp-url">{t("capabilities:mcp.url")}</FieldLabel>
                      <Input
                        id="mcp-url"
                        className="font-mono"
                        placeholder="https://mcp.example.com/mcp"
                        value={url}
                        onChange={(e) => setUrl(e.target.value.trim())}
                      />
                    </Field>
                    <Field>
                      <FieldLabel>{t("capabilities:mcp.transport")}</FieldLabel>
                      <ToggleGroup
                        variant="outline"
                        size="sm"
                        aria-label={t("capabilities:mcp.transport")}
                        value={[transport]}
                        onValueChange={(v) =>
                          v[0] && setTransport(v[0] as "streamable_http" | "sse")
                        }
                      >
                        <ToggleGroupItem value="streamable_http">Streamable HTTP</ToggleGroupItem>
                        <ToggleGroupItem value="sse">SSE</ToggleGroupItem>
                      </ToggleGroup>
                    </Field>
                  </div>
                  {transport === "sse" ? (
                    <FieldDescription>{t("capabilities:mcp.sseHelp")}</FieldDescription>
                  ) : null}
                  <Field>
                    <FieldLabel>{t("capabilities:mcp.deliveryMode")}</FieldLabel>
                    <ToggleGroup
                      variant="outline"
                      size="sm"
                      aria-label={t("capabilities:mcp.deliveryMode")}
                      value={[deliveryMode]}
                      onValueChange={(v) => v[0] && setDeliveryMode(v[0] as "direct" | "gateway")}
                    >
                      <ToggleGroupItem value="gateway">
                        {t("capabilities:mcp.deliveryModes.gateway")}
                      </ToggleGroupItem>
                      <ToggleGroupItem value="direct">
                        {t("capabilities:mcp.deliveryModes.direct")}
                      </ToggleGroupItem>
                    </ToggleGroup>
                    <FieldDescription>
                      {deliveryMode === "gateway"
                        ? t("capabilities:mcp.deliveryHelp.gateway")
                        : t("capabilities:mcp.deliveryHelp.direct")}
                    </FieldDescription>
                  </Field>
                  <Field>
                    <FieldLabel>{t("capabilities:mcp.headers")}</FieldLabel>
                    <ValueRows
                      label={t("capabilities:mcp.headers")}
                      rows={headers}
                      onChange={setHeaders}
                      secrets={secretOptions}
                      namePlaceholder="Authorization"
                      withPrefix
                      tenant={tenant}
                      projectId={projectId}
                      serverName={name}
                      fieldKind="header"
                      legacyPlaintextKeys={legacyPlaintextKeys}
                    />
                  </Field>
                </>
              )}
              <AgentPicker
                tenant={tenant}
                capability="mcp"
                idPrefix="mcp-agent"
                value={agents}
                onChange={setAgents}
              />
              {initial ? null : (
                <Field>
                  <FieldLabel>{t("capabilities:fields.mode")}</FieldLabel>
                  <ToggleGroup
                    variant="outline"
                    size="sm"
                    aria-label={t("capabilities:fields.mode")}
                    value={[mode]}
                    onValueChange={(v) => v[0] && setMode(v[0] as "default" | "optional")}
                  >
                    <ToggleGroupItem value="default">
                      {t("capabilities:modes.default")}
                    </ToggleGroupItem>
                    <ToggleGroupItem value="optional">
                      {t("capabilities:modes.optional")}
                    </ToggleGroupItem>
                  </ToggleGroup>
                </Field>
              )}
            </FieldGroup>
          </div>
        )}

        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={closeGuard.requestClose}>
            {viewMode === "market" ? t("common:actions.close") : t("common:actions.cancel")}
          </Button>
          {viewMode !== "market" ? (
            <Button disabled={!valid || save.isPending} onClick={handleSave}>
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...closeGuard.confirmProps} />
    </Dialog>
  );
}
