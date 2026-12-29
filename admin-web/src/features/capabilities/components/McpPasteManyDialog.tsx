import { useMutation, useQueryClient } from "@tanstack/react-query";
import { CheckCircle2Icon, TriangleAlertIcon, XCircleIcon } from "~/components/icons";
import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage } from "~/api/errors";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { capKeys } from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import { McpNameWarning } from "~/features/capabilities/components/McpNameWarning";
import type { ValueRef } from "~/features/capabilities/components/ValueRows";
import { CAPABILITY_NAME_RE, valueRowsValid } from "~/features/capabilities/limits";
import { type ParsedMcpServer, recordToValueRefs } from "~/features/capabilities/mcpPaste";
import { detectSensitiveCredential, isEnvPlaceholder } from "~/features/capabilities/secretFilter";
import { DEFAULT_BULK_CONCURRENCY, mapWithConcurrency } from "~/lib/concurrency";

type ItemResult = { status: "created" | "failed"; error?: string };

type PreparedServer = {
  index: number;
  server: ParsedMcpServer;
  envRows: ValueRef[];
  headerRows: ValueRef[];
  blockReason: string | null;
  hasCredentialWarn: boolean;
};

type McpPasteManyDialogProps = {
  tenant: string;
  projectId?: string;
  servers: ParsedMcpServer[];
  existingNames: ReadonlySet<string>;
  loadingExisting?: boolean;
  secrets: { id: string; name: string }[];
  onClose: () => void;
  onDone: () => void;
};

async function importSelectedMcpServers(args: {
  tenant: string;
  projectId?: string;
  selectedItems: PreparedServer[];
  names: Record<number, string>;
  deliveryMode: "gateway" | "direct";
  agents: AgentKind[];
  mode: "default" | "optional";
}): Promise<Record<number, ItemResult>> {
  const scope = args.projectId ? "project" : "tenant";
  const entries = await mapWithConcurrency(
    args.selectedItems,
    DEFAULT_BULK_CONCURRENCY,
    async (p): Promise<[number, ItemResult]> => {
      const targetName = (args.names[p.index] ?? p.server.name).trim();
      try {
        if (p.server.kind === "remote" && args.deliveryMode === "gateway") {
          await api.mcpServers.createGateway({
            headers: { "X-OpenGent-Tenant": args.tenant },
            body: {
              scope,
              project_id: args.projectId,
              name: targetName,
              description: "",
              remote: {
                url: p.server.url!,
                transport: p.server.transport ?? "streamable_http",
                headers: p.headerRows,
              },
              applicable_agents: args.agents,
              mode: args.mode,
            },
          });
        } else {
          await api.mcpServers.create({
            headers: { "X-OpenGent-Tenant": args.tenant },
            body: {
              scope,
              project_id: args.projectId,
              name: targetName,
              description: "",
              kind: p.server.kind,
              stdio:
                p.server.kind === "stdio"
                  ? {
                      command: p.server.command!,
                      args: p.server.args ?? [],
                      env: p.envRows,
                    }
                  : undefined,
              remote:
                p.server.kind === "remote"
                  ? {
                      url: p.server.url!,
                      transport: p.server.transport ?? "streamable_http",
                      headers: p.headerRows,
                    }
                  : undefined,
              applicable_agents: args.agents,
              mode: args.mode,
            },
          });
        }
        return [p.index, { status: "created" }];
      } catch (err) {
        return [p.index, { status: "failed", error: errorMessage(err) }];
      }
    },
  );
  const out: Record<number, ItemResult> = {};
  for (const [index, result] of entries) {
    out[index] = result;
  }
  return out;
}

export function McpPasteManyDialog({
  tenant,
  projectId,
  servers,
  existingNames,
  loadingExisting = false,
  secrets,
  onClose,
  onDone,
}: McpPasteManyDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const qc = useQueryClient();
  const id = useId();

  const secretsByName = new Map<string, string[]>();
  const secretIds = new Set<string>();
  for (const s of secrets) {
    secretIds.add(s.id);
    const list = secretsByName.get(s.name) ?? [];
    list.push(s.id);
    secretsByName.set(s.name, list);
  }

  const prepared: PreparedServer[] = servers.map((server, index) => {
    const envRes = recordToValueRefs(server.env, secretsByName, secretIds);
    const headerRes = recordToValueRefs(server.headers, secretsByName, secretIds);
    let blockReason: string | null = null;
    if (
      server.kind === "remote" &&
      (!/^https:\/\/\S+$/.test(server.url ?? "") || (server.url ?? "").includes("#"))
    ) {
      blockReason = t("capabilities:mcp.pasteMany.invalidUrl");
    } else if (server.kind === "stdio" && !(server.command ?? "").trim()) {
      blockReason = t("capabilities:mcp.pasteMany.invalidCommand");
    } else if (
      envRes.unresolvedSecretNames.length > 0 ||
      headerRes.unresolvedSecretNames.length > 0
    ) {
      blockReason = t("capabilities:mcp.pasteMany.unresolvedSecret", {
        names: [...envRes.unresolvedSecretNames, ...headerRes.unresolvedSecretNames].join(", "),
      });
    } else if (
      envRes.ambiguousSecretNames.length > 0 ||
      headerRes.ambiguousSecretNames.length > 0
    ) {
      blockReason = t("capabilities:mcp.pasteMany.ambiguousSecret", {
        names: [...envRes.ambiguousSecretNames, ...headerRes.ambiguousSecretNames].join(", "),
      });
    } else if (
      server.kind === "remote" &&
      headerRes.rows.some(
        (r) =>
          !r.secret_id && detectSensitiveCredential(r.name, r.value ?? "", "header") === "block",
      )
    ) {
      const hasPlaceholder = headerRes.rows.some(
        (r) => !r.secret_id && isEnvPlaceholder(r.value ?? ""),
      );
      blockReason = hasPlaceholder
        ? t("capabilities:mcp.pasteMany.unresolvedPlaceholder")
        : t("capabilities:mcp.pasteMany.plaintextCredential");
    } else if (
      server.kind === "stdio" &&
      envRes.rows.some(
        (r) => !r.secret_id && detectSensitiveCredential(r.name, r.value ?? "", "env") === "block",
      )
    ) {
      const hasPlaceholder = envRes.rows.some(
        (r) => !r.secret_id && isEnvPlaceholder(r.value ?? ""),
      );
      blockReason = hasPlaceholder
        ? t("capabilities:mcp.pasteMany.unresolvedPlaceholder")
        : t("capabilities:mcp.pasteMany.plaintextCredentialEnv");
    } else if (
      server.kind === "remote"
        ? !valueRowsValid(headerRes.rows, "header")
        : !valueRowsValid(envRes.rows, "env")
    ) {
      blockReason = t("capabilities:mcp.pasteMany.invalidValues");
    }
    const hasCredentialWarn =
      server.kind === "remote"
        ? headerRes.rows.some(
            (r) =>
              !r.secret_id && detectSensitiveCredential(r.name, r.value ?? "", "header") === "warn",
          )
        : envRes.rows.some(
            (r) =>
              !r.secret_id && detectSensitiveCredential(r.name, r.value ?? "", "env") === "warn",
          );
    return {
      index,
      server,
      envRows: envRes.rows,
      headerRows: headerRes.rows,
      blockReason,
      hasCredentialWarn,
    };
  });

  const [names, setNames] = useState<Record<number, string>>(() =>
    Object.fromEntries(servers.map((s, idx) => [idx, s.name])),
  );
  const [selected, setSelected] = useState<ReadonlySet<number>>(() => {
    const init = new Set<number>();
    for (const p of prepared) {
      if (!p.blockReason && p.server.name && !existingNames.has(p.server.name)) {
        init.add(p.index);
      }
    }
    return init;
  });
  const existingKey = [...existingNames].sort().join("\0");
  const [prevExistingKey, setPrevExistingKey] = useState(existingKey);
  if (existingKey !== prevExistingKey) {
    setPrevExistingKey(existingKey);
    const filtered = new Set<number>();
    let changed = false;
    for (const idx of selected) {
      const n = (names[idx] ?? servers[idx]?.name ?? "").trim();
      if (n && existingNames.has(n)) {
        changed = true;
      } else {
        filtered.add(idx);
      }
    }
    if (changed) setSelected(filtered);
  }
  const [deliveryMode, setDeliveryMode] = useState<"gateway" | "direct">("gateway");
  const [agents, setAgents] = useState<AgentKind[]>([]);
  const [mode, setMode] = useState<"default" | "optional">("default");
  const [results, setResults] = useState<Record<number, ItemResult>>({});

  const selectedItems = prepared.filter((p) => selected.has(p.index));
  const hasSelectedRemote = selectedItems.some((p) => p.server.kind === "remote");

  const dupCounts = new Map<string, number>();
  for (const p of selectedItems) {
    const n = (names[p.index] ?? p.server.name).trim();
    if (n) dupCounts.set(n, (dupCounts.get(n) ?? 0) + 1);
  }
  const duplicates = new Set([...dupCounts.entries()].filter(([, v]) => v > 1).map(([k]) => k));

  const canImport =
    !loadingExisting &&
    selectedItems.length > 0 &&
    duplicates.size === 0 &&
    selectedItems.every((p) => {
      const n = (names[p.index] ?? p.server.name).trim();
      return !p.blockReason && CAPABILITY_NAME_RE.test(n) && !existingNames.has(n);
    });

  const importMut = useMutation({
    mutationFn: () =>
      importSelectedMcpServers({
        tenant,
        projectId,
        selectedItems,
        names,
        deliveryMode,
        agents,
        mode,
      }),
    onSuccess: (out) => {
      setResults((prev) => ({ ...prev, ...out }));
      const entries = Object.entries(out);
      const created = entries.filter(([, r]) => r.status === "created").length;
      const failed = entries.filter(([, r]) => r.status === "failed").length;
      if (created > 0) {
        void qc.invalidateQueries({ queryKey: capKeys.kind(tenant, "mcp") });
        void qc.invalidateQueries({ queryKey: capKeys.assignmentLists(tenant) });
        void qc.invalidateQueries({ queryKey: capKeys.marketplace(tenant) });
        toast.add({
          type: failed > 0 ? "info" : "success",
          title: t("capabilities:mcp.pasteMany.doneSummary", {
            created,
            total: entries.length,
          }),
        });
      }
      setSelected((prev) => {
        const next = new Set(prev);
        for (const [k, r] of entries) {
          if (r.status === "created") next.delete(Number(k));
        }
        return next;
      });
      if (failed === 0 && created > 0) {
        onDone();
      }
    },
  });

  return (
    <Dialog open onOpenChange={(o) => !o && !importMut.isPending && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            {t("capabilities:mcp.pasteMany.title", { count: servers.length })}
          </DialogTitle>
        </DialogHeader>
        <div className="flex max-h-[65vh] flex-col gap-4 overflow-y-auto pr-1">
          <p className="text-xs text-muted-foreground">
            {t("capabilities:mcp.pasteMany.description")}
          </p>

          {duplicates.size > 0 ? (
            <Alert variant="destructive">
              <TriangleAlertIcon />
              <AlertDescription>
                {t("capabilities:skill.import.duplicateNames", {
                  names: [...duplicates].join(", "),
                })}
              </AlertDescription>
            </Alert>
          ) : null}

          <div className="flex max-h-64 flex-col divide-y overflow-y-auto rounded-lg border">
            {prepared.map((p) => {
              const targetName = names[p.index] ?? p.server.name;
              const trimmed = targetName.trim();
              const alreadyExists = trimmed !== "" && existingNames.has(trimmed);
              const checked = selected.has(p.index);
              const result = results[p.index];
              const isCreated = result?.status === "created";
              const disabled = Boolean(p.blockReason) || isCreated || importMut.isPending;
              const nameInvalid =
                checked &&
                (!CAPABILITY_NAME_RE.test(trimmed) || alreadyExists || duplicates.has(trimmed));
              return (
                <div key={p.index} className="flex items-start gap-3 p-3">
                  <Checkbox
                    id={`${id}-${p.index}`}
                    checked={checked}
                    disabled={disabled}
                    onCheckedChange={(on) =>
                      setSelected((prev) => {
                        const next = new Set(prev);
                        if (on) next.add(p.index);
                        else next.delete(p.index);
                        return next;
                      })
                    }
                  />
                  <div className="flex min-w-0 flex-1 flex-col gap-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <label
                        htmlFor={`${id}-${p.index}`}
                        className="cursor-pointer font-mono text-sm font-medium"
                      >
                        {p.server.name || `#${p.index + 1}`}
                      </label>
                      <Badge variant="outline" className="text-xs">
                        {t(`capabilities:mcp.kinds.${p.server.kind}`)}
                      </Badge>
                      {alreadyExists && !isCreated ? (
                        <Badge variant="secondary" className="text-xs">
                          {t("capabilities:mcp.pasteMany.existsBadge")}
                        </Badge>
                      ) : null}
                      {result?.status === "created" ? (
                        <Badge variant="secondary" className="gap-1 text-xs">
                          <CheckCircle2Icon className="size-3" />
                          {t("capabilities:skill.import.statusCreated")}
                        </Badge>
                      ) : result?.status === "failed" ? (
                        <Badge variant="destructive" className="gap-1 text-xs">
                          <XCircleIcon className="size-3" />
                          {result.error}
                        </Badge>
                      ) : null}
                    </div>
                    <p className="truncate font-mono text-xs text-muted-foreground">
                      {p.server.kind === "remote"
                        ? p.server.url
                        : [p.server.command, ...(p.server.args ?? [])].join(" ")}
                    </p>
                    {p.blockReason ? (
                      <p className="flex items-center gap-1 text-xs text-destructive">
                        <TriangleAlertIcon className="size-3.5 shrink-0" />
                        <span>{p.blockReason}</span>
                      </p>
                    ) : p.hasCredentialWarn ? (
                      <p className="flex items-center gap-1 text-xs text-muted-foreground">
                        <TriangleAlertIcon className="size-3.5 shrink-0" />
                        <span>{t("capabilities:mcp.credentialWarn")}</span>
                      </p>
                    ) : null}
                    {!p.blockReason && !isCreated ? (
                      <>
                        <Input
                          aria-label={t("capabilities:fields.name")}
                          className="mt-1 h-7 max-w-64 font-mono text-xs"
                          aria-invalid={nameInvalid}
                          value={targetName}
                          disabled={importMut.isPending}
                          onChange={(e) =>
                            setNames((prev) => ({ ...prev, [p.index]: e.target.value }))
                          }
                        />
                        <McpNameWarning name={targetName} />
                      </>
                    ) : null}
                  </div>
                </div>
              );
            })}
          </div>

          {hasSelectedRemote ? (
            <Field>
              <FieldLabel>{t("capabilities:mcp.deliveryMode")}</FieldLabel>
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("capabilities:mcp.deliveryMode")}
                value={[deliveryMode]}
                onValueChange={(v) => v[0] && setDeliveryMode(v[0] as "gateway" | "direct")}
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
          ) : null}

          <AgentPicker
            tenant={tenant}
            capability="mcp"
            idPrefix={`${id}-agent`}
            value={agents}
            onChange={setAgents}
          />
          <Field>
            <FieldLabel>{t("capabilities:fields.mode")}</FieldLabel>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("capabilities:fields.mode")}
              value={[mode]}
              onValueChange={(v) => v[0] && setMode(v[0] as "default" | "optional")}
            >
              <ToggleGroupItem value="default">{t("capabilities:modes.default")}</ToggleGroupItem>
              <ToggleGroupItem value="optional">{t("capabilities:modes.optional")}</ToggleGroupItem>
            </ToggleGroup>
          </Field>
        </div>
        <DialogFooter>
          <Button variant="outline" disabled={importMut.isPending} onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button disabled={!canImport || importMut.isPending} onClick={() => importMut.mutate()}>
            {importMut.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("capabilities:mcp.pasteMany.submit", { count: selectedItems.length })}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
