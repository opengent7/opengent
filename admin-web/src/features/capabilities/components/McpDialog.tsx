import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { capKeys } from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import { ValueRows, type ValueRef } from "~/features/capabilities/components/ValueRows";
import {
  CAPABILITY_DESCRIPTION_MAX,
  CAPABILITY_NAME_RE,
  valueRowsValid,
} from "~/features/capabilities/limits";
import { secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Mcp = components["schemas"]["McpServer"];
type Install = { type: "npm" | "pypi"; package: string; version: string };
const NO_INSTALL = "__none__";

type McpDialogProps = {
  tenant: string;
  projectId?: string;
  initial: Mcp | null;
  onClose: () => void;
  onCreated?: (m: Mcp) => void;
};

export function McpDialog({ tenant, projectId, initial, onClose, onCreated }: McpDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const secrets = useQuery(
    secretsQuery(tenant, projectId ? { project_id: projectId } : { scope: "tenant" }),
  );
  const [name, setName] = useState(initial?.name ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [kind, setKind] = useState<"stdio" | "remote">(initial?.kind ?? "stdio");
  const [command, setCommand] = useState(initial?.stdio?.command ?? "");
  const [argsText, setArgsText] = useState((initial?.stdio?.args ?? []).join("\n"));
  const [env, setEnv] = useState<ValueRef[]>(initial?.stdio?.env ?? []);
  const [install, setInstall] = useState<Install | null>(
    (initial?.stdio?.install as Install | undefined) ?? null,
  );
  const [url, setUrl] = useState(initial?.remote?.url ?? "");
  const [transport, setTransport] = useState<"streamable_http" | "sse">(
    initial?.remote?.transport ?? "streamable_http",
  );
  const [deliveryMode, setDeliveryMode] = useState<"direct" | "gateway">(
    initial ? (initial.delivery_mode ?? "direct") : "gateway",
  );
  const [headers, setHeaders] = useState<ValueRef[]>(initial?.remote?.headers ?? []);
  const [agents, setAgents] = useState<AgentKind[]>(
    (initial?.applicable_agents as AgentKind[] | undefined) ?? [],
  );
  const [mode, setMode] = useState<"default" | "optional">("default");
  const [error, setError] = useState<unknown>(null);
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
  // 初始化后的快照作为未保存修改的基线。
  const [baselineSignature] = useState(draftSignature);

  const valid =
    CAPABILITY_NAME_RE.test(name.trim()) &&
    description.length <= CAPABILITY_DESCRIPTION_MAX &&
    (kind === "stdio"
      ? command.trim() !== "" &&
        valueRowsValid(env, "env") &&
        (!install || (install.package.trim() !== "" && install.version.trim() !== ""))
      : /^https:\/\/\S+$/.test(url) &&
        !url.includes("#") &&
        url.length <= 512 &&
        valueRowsValid(headers, "header"));
  const save = useApiMutation({
    mutationFn: () => {
      const parseCreateArgs = (text: string) =>
        text
          .split("\n")
          .map((a) => a.trim())
          .filter(Boolean);
      if (initial) {
        const descriptionChanged = description !== (initial.description ?? "");
        const initialAgents = (initial.applicable_agents as AgentKind[] | undefined) ?? [];
        const agentsChanged =
          agents.length !== initialAgents.length ||
          [...agents].sort().join("\0") !== [...initialAgents].sort().join("\0");

        const initialArgs = initial.stdio?.args ?? [];
        const initialArgsText = initialArgs.join("\n");
        const argsChanged = argsText !== initialArgsText;
        const stdioConfigChanged =
          kind === "stdio" &&
          (command !== (initial.stdio?.command ?? "") ||
            argsChanged ||
            JSON.stringify(env) !== JSON.stringify(initial.stdio?.env ?? []) ||
            JSON.stringify(install ?? null) !== JSON.stringify(initial.stdio?.install ?? null));
        // 编辑已有 stdio 参数时保留每行空串与前后空白，避免改动某行时误改兄弟参数。
        const editedArgs = argsText === "" ? [] : argsText.split("\n");
        const patchStdio = stdioConfigChanged
          ? {
              command: command.trim(),
              args: argsChanged ? editedArgs : initialArgs,
              env,
              install: install ?? undefined,
            }
          : undefined;

        const initialDeliveryMode = initial.delivery_mode ?? "direct";
        const modeChanged = kind === "remote" && deliveryMode !== initialDeliveryMode;
        const remoteConfigChanged =
          kind === "remote" &&
          (url !== (initial.remote?.url ?? "") ||
            transport !== (initial.remote?.transport ?? "streamable_http") ||
            JSON.stringify(headers) !== JSON.stringify(initial.remote?.headers ?? []) ||
            modeChanged);

        if (modeChanged && deliveryMode === "gateway") {
          const gatewayRemote = { url, transport, headers };
          return api.mcpServers.updateGateway({
            path: { mcp_server: initial.id },
            body: {
              ...(descriptionChanged ? { description } : {}),
              remote: gatewayRemote,
              expected_config_version: initial.config_version,
              ...(agentsChanged ? { applicable_agents: agents } : {}),
            },
          });
        }
        // 配置变更走带乐观锁的 /config（旧控制面 404，防滚动升级静默丢弃版本校验）；未切模式时省略 delivery_mode 保留原值。
        const patchRemote = remoteConfigChanged ? { url, transport, headers } : undefined;
        if (stdioConfigChanged || remoteConfigChanged) {
          return api.mcpServers.updateConfig({
            path: { mcp_server: initial.id },
            body: {
              expected_config_version: initial.config_version,
              ...(descriptionChanged ? { description } : {}),
              ...(patchStdio ? { stdio: patchStdio } : {}),
              ...(patchRemote ? { remote: patchRemote } : {}),
              ...(modeChanged ? { delivery_mode: "direct" as const } : {}),
              ...(agentsChanged ? { applicable_agents: agents } : {}),
            },
          });
        }
        return api.mcpServers.update({
          path: { mcp_server: initial.id },
          body: {
            ...(descriptionChanged ? { description } : {}),
            ...(agentsChanged ? { applicable_agents: agents } : {}),
          },
        });
      }
      const stdio =
        kind === "stdio"
          ? {
              command: command.trim(),
              args: parseCreateArgs(argsText),
              env,
              install: install ?? undefined,
            }
          : undefined;
      if (kind === "remote" && deliveryMode === "gateway") {
        const gatewayRemote = { url, transport, headers };
        return api.mcpServers.createGateway({
          body: {
            scope: projectId ? "project" : "tenant",
            project_id: projectId,
            name: name.trim(),
            description,
            remote: gatewayRemote,
            applicable_agents: agents,
            mode,
          },
        });
      }
      const directRemote = kind === "remote" ? { url, transport, headers } : undefined;
      return api.mcpServers.create({
        body: {
          scope: projectId ? "project" : "tenant",
          project_id: projectId,
          name: name.trim(),
          description,
          kind,
          stdio,
          remote: directRemote,
          applicable_agents: agents,
          mode,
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
    dirty: draftSignature !== baselineSignature,
    onClose,
    blocked: save.isPending,
  });
  const secretOptions = (secrets.data?.items ?? [])
    .filter((s) => s.type !== "file")
    .map((s) => ({ id: s.id, name: s.name }));
  return (
    <Dialog open onOpenChange={closeGuard.onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            {initial
              ? t("capabilities:mcp.edit", { name: initial.name })
              : t("capabilities:mcp.create")}
          </DialogTitle>
        </DialogHeader>
        <div className="max-h-[65vh] overflow-y-auto">
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            <div className="grid gap-3 sm:grid-cols-2">
              <Field>
                <FieldLabel htmlFor="mcp-name">{t("capabilities:fields.name")}</FieldLabel>
                <Input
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
                <ToggleGroupItem value="stdio">{t("capabilities:mcp.kinds.stdio")}</ToggleGroupItem>
                <ToggleGroupItem value="remote">
                  {t("capabilities:mcp.kinds.remote")}
                </ToggleGroupItem>
              </ToggleGroup>
            </Field>
            {kind === "stdio" ? (
              <>
                <Field>
                  <FieldLabel htmlFor="mcp-command">{t("capabilities:mcp.command")}</FieldLabel>
                  <Input
                    id="mcp-command"
                    className="font-mono"
                    placeholder="npx"
                    value={command}
                    onChange={(e) => setCommand(e.target.value)}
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
                      onValueChange={(v) => v[0] && setTransport(v[0] as "streamable_http" | "sse")}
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
                  />
                </Field>
              </>
            )}
            <AgentPicker idPrefix="mcp-agent" value={agents} onChange={setAgents} />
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
        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={closeGuard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!valid || save.isPending}
            onClick={() => {
              setError(null);
              save.mutate(undefined, { onError: setError });
            }}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...closeGuard.confirmProps} />
    </Dialog>
  );
}
