import { useMutation, useQueryClient } from "@tanstack/react-query";
import { CircleCheckIcon, CircleXIcon, TriangleAlertIcon } from "~/components/icons";
import { memo, useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage } from "~/api/errors";
import { DebouncedSearchInput } from "~/components/DebouncedSearchInput";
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

type SecretItem = { id: string; name: string };

type McpPasteManyDialogProps = {
  tenant: string;
  projectId?: string;
  servers: ParsedMcpServer[];
  existingNames: ReadonlySet<string>;
  loadingExisting?: boolean;
  secrets: SecretItem[];
  onClose: () => void;
  onDone: () => void;
};

const MCP_PAGE_SIZE = 25;

type PreparedCacheEntry = {
  secrets: readonly SecretItem[];
  lang: string;
  prepared: PreparedServer[];
};

const preparedCache = new WeakMap<readonly ParsedMcpServer[], PreparedCacheEntry>();

function prepareServers(
  servers: readonly ParsedMcpServer[],
  secrets: readonly SecretItem[],
  lang: string,
  t: (key: string, opts?: Record<string, unknown>) => string,
): PreparedServer[] {
  const hit = preparedCache.get(servers);
  if (hit && hit.secrets === secrets && hit.lang === lang) {
    return hit.prepared;
  }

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

  preparedCache.set(servers, { secrets, lang, prepared });
  return prepared;
}

type McpPasteRowProps = {
  idPrefix: string;
  item: PreparedServer;
  targetName: string;
  alreadyExists: boolean;
  checked: boolean;
  duplicate: boolean;
  result: ItemResult | undefined;
  pending: boolean;
  onToggle: (index: number, checked: boolean) => void;
  onNameChange: (index: number, value: string) => void;
};

const McpPasteRow = memo(function McpPasteRow({
  idPrefix,
  item: p,
  targetName,
  alreadyExists,
  checked,
  duplicate,
  result,
  pending,
  onToggle,
  onNameChange,
}: McpPasteRowProps) {
  const { t } = useTranslation(["capabilities"]);
  const trimmed = targetName.trim();
  const isCreated = result?.status === "created";
  const disabled = Boolean(p.blockReason) || isCreated || pending;
  const nameInvalid = checked && (!CAPABILITY_NAME_RE.test(trimmed) || alreadyExists || duplicate);

  return (
    <div className="flex items-start gap-3 p-3">
      <Checkbox
        id={`${idPrefix}-${p.index}`}
        checked={checked}
        disabled={disabled}
        onCheckedChange={(on) => onToggle(p.index, Boolean(on))}
      />
      <div className="flex min-w-0 flex-1 flex-col gap-1">
        <div className="flex flex-wrap items-center gap-2">
          <label
            htmlFor={`${idPrefix}-${p.index}`}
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
              <CircleCheckIcon className="size-3" />
              {t("capabilities:skill.import.statusCreated")}
            </Badge>
          ) : result?.status === "failed" ? (
            <Badge variant="destructive" className="gap-1 text-xs">
              <CircleXIcon className="size-3" />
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
              disabled={pending}
              onChange={(e) => onNameChange(p.index, e.target.value)}
            />
            <McpNameWarning name={targetName} />
          </>
        ) : null}
      </div>
    </div>
  );
});

type McpPasteServerListProps = {
  idPrefix: string;
  prepared: readonly PreparedServer[];
  names: Record<number, string>;
  existingNames: ReadonlySet<string>;
  selected: ReadonlySet<number>;
  duplicates: ReadonlySet<string>;
  results: Record<number, ItemResult>;
  pending: boolean;
  onToggle: (index: number, checked: boolean) => void;
  onNameChange: (index: number, value: string) => void;
};

function matchesMcpSearch(item: PreparedServer, targetName: string, needle: string): boolean {
  if (item.server.name.toLowerCase().includes(needle)) return true;
  if (targetName.toLowerCase().includes(needle)) return true;
  if (item.server.kind === "remote") {
    return (item.server.url ?? "").toLowerCase().includes(needle);
  }
  const cmd = [item.server.command, ...(item.server.args ?? [])].join(" ").toLowerCase();
  return cmd.includes(needle);
}

function McpPasteServerList({
  idPrefix,
  prepared,
  names,
  existingNames,
  selected,
  duplicates,
  results,
  pending,
  onToggle,
  onNameChange,
}: McpPasteServerListProps) {
  const { t } = useTranslation(["common"]);
  const listRef = useRef<HTMLDivElement>(null);
  const [search, setSearch] = useState("");
  const [page, setPage] = useState(0);
  const paginated = prepared.length > MCP_PAGE_SIZE;
  const needle = paginated ? search.trim().toLowerCase() : "";
  const filtered = needle
    ? prepared.filter((p) => matchesMcpSearch(p, names[p.index] ?? p.server.name, needle))
    : prepared;
  const totalPages = paginated ? Math.max(1, Math.ceil(filtered.length / MCP_PAGE_SIZE)) : 1;
  const safePage = Math.min(page, totalPages - 1);
  const pageStart = paginated ? safePage * MCP_PAGE_SIZE : 0;
  const pageItems = paginated ? filtered.slice(pageStart, pageStart + MCP_PAGE_SIZE) : filtered;

  const goToPage = (nextPage: number) => {
    setPage(nextPage);
    if (listRef.current) {
      listRef.current.scrollTop = 0;
    }
  };

  return (
    <div className="flex flex-col gap-2">
      {paginated ? (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <DebouncedSearchInput
            value={search || undefined}
            onCommit={(next) => {
              setSearch(next ?? "");
              setPage(0);
            }}
            className="w-64"
            placeholder={t("common:search.placeholderGeneric")}
            aria-label={t("common:search.placeholderGeneric")}
            clearSize="icon-xs"
          />
          <span className="text-xs text-muted-foreground tabular-nums">
            {t("common:table.showingOf", {
              shown: pageItems.length,
              total: filtered.length,
            })}
          </span>
        </div>
      ) : null}

      <div
        ref={listRef}
        className="flex max-h-64 flex-col divide-y overflow-y-auto rounded-lg border"
      >
        {pageItems.length === 0 ? (
          <p className="p-4 text-center text-xs text-muted-foreground">
            {t("common:table.noMatch")}
          </p>
        ) : (
          pageItems.map((p) => {
            const targetName = names[p.index] ?? p.server.name;
            const trimmed = targetName.trim();
            const alreadyExists = trimmed !== "" && existingNames.has(trimmed);
            return (
              <McpPasteRow
                key={p.index}
                idPrefix={idPrefix}
                item={p}
                targetName={targetName}
                alreadyExists={alreadyExists}
                checked={selected.has(p.index)}
                duplicate={duplicates.has(trimmed)}
                result={results[p.index]}
                pending={pending}
                onToggle={onToggle}
                onNameChange={onNameChange}
              />
            );
          })
        )}
      </div>

      {totalPages > 1 ? (
        <div className="flex items-center justify-between gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={safePage === 0}
            onClick={() => goToPage(safePage - 1)}
          >
            {t("common:table.prev")}
          </Button>
          <span className="text-xs text-muted-foreground tabular-nums">
            {safePage + 1} / {totalPages}
          </span>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={safePage >= totalPages - 1}
            onClick={() => goToPage(safePage + 1)}
          >
            {t("common:table.next")}
          </Button>
        </div>
      ) : null}
    </div>
  );
}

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
  const { t, i18n } = useTranslation(["capabilities", "common"]);
  const qc = useQueryClient();
  const id = useId();
  const lang = i18n.resolvedLanguage ?? i18n.language;

  const prepared = prepareServers(servers, secrets, lang, (key, opts) =>
    String(t(key as never, opts)),
  );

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
  const [prevExistingNames, setPrevExistingNames] = useState(existingNames);
  if (existingNames !== prevExistingNames) {
    setPrevExistingNames(existingNames);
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

  const [handleToggle] = useState(
    () => (index: number, on: boolean) =>
      setSelected((prev) => {
        const next = new Set(prev);
        if (on) next.add(index);
        else next.delete(index);
        return next;
      }),
  );
  const [handleNameChange] = useState(
    () => (index: number, value: string) =>
      setNames((prev) => (prev[index] === value ? prev : { ...prev, [index]: value })),
  );

  const selectedItems: PreparedServer[] = [];
  let hasSelectedRemote = false;
  let allSelectedValid = true;
  const seenNames = new Set<string>();
  const duplicates = new Set<string>();

  for (let i = 0; i < prepared.length; i++) {
    const p = prepared[i]!;
    if (!selected.has(p.index)) continue;
    selectedItems.push(p);
    if (p.server.kind === "remote") hasSelectedRemote = true;
    const n = (names[p.index] ?? p.server.name).trim();
    if (n) {
      if (seenNames.has(n)) duplicates.add(n);
      else seenNames.add(n);
    }
    if (
      allSelectedValid &&
      (p.blockReason || !CAPABILITY_NAME_RE.test(n) || existingNames.has(n))
    ) {
      allSelectedValid = false;
    }
  }

  const canImport =
    !loadingExisting && selectedItems.length > 0 && duplicates.size === 0 && allSelectedValid;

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

          <McpPasteServerList
            idPrefix={id}
            prepared={prepared}
            names={names}
            existingNames={existingNames}
            selected={selected}
            duplicates={duplicates}
            results={results}
            pending={importMut.isPending}
            onToggle={handleToggle}
            onNameChange={handleNameChange}
          />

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
