import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  CheckCircle2Icon,
  FileArchiveIcon,
  FolderGit2Icon,
  SearchIcon,
  SparklesIcon,
  TriangleAlertIcon,
  XCircleIcon,
} from "lucide-react";
import { useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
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
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  batchImportSkills,
  capKeys,
  mcpQuery,
  type ProbeSkillCandidate,
  type ProbeSkillResponse,
  probeSkillSource,
} from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import { CapabilityDiscoverSection } from "~/features/capabilities/components/CapabilityDiscoverSection";
import { CAPABILITY_DESCRIPTION_MAX, CAPABILITY_NAME_RE } from "~/features/capabilities/limits";
import { filterGitTokenSecrets, gatewayMcpSecretIds } from "~/features/capabilities/secretFilter";
import { secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { formatBytes } from "~/lib/format";
import { cn } from "~/lib/utils";

type Skill = components["schemas"]["Skill"];
type ImportItemResult = components["schemas"]["ImportSkillItemResult"];

export type SkillCreateTab = "url" | "zip" | "market" | "manual";

const MAX_ZIP = 10 * 1024 * 1024;
const MAX_CONTENT_BYTES = 512 * 1024;
const NO_SECRET = "__none__";

function looksLikeSkillSource(raw: string): boolean {
  const s = raw.trim();
  if (!s) return true;
  if (/^https?:\/\//i.test(s)) return true;
  if (/^(npx|pnpm|bunx)\s+/i.test(s)) return true;
  if (/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+/.test(s)) return true;
  return false;
}

function byteLength(s: string): number {
  return new TextEncoder().encode(s).byteLength;
}

type SkillDialogProps = {
  tenant: string;
  projectId?: string;
  initial: Skill | null;
  defaultTab?: SkillCreateTab;
  onClose: () => void;
  onCreated?: (s: Skill) => void;
};

export function SkillDialog({
  tenant,
  projectId,
  initial,
  defaultTab = "url",
  onClose,
  onCreated,
}: SkillDialogProps) {
  if (initial) {
    return <SkillEditDialog tenant={tenant} initial={initial} onClose={onClose} />;
  }
  return (
    <SkillCreateDialog
      tenant={tenant}
      projectId={projectId}
      defaultTab={defaultTab}
      onClose={onClose}
      onCreated={onCreated}
    />
  );
}

function SkillEditDialog({
  tenant,
  initial,
  onClose,
}: {
  tenant: string;
  initial: Skill;
  onClose: () => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [description, setDescription] = useState(initial.description ?? "");
  const [agents, setAgents] = useState<AgentKind[]>(
    (initial.applicable_agents as AgentKind[] | undefined) ?? [],
  );
  const [error, setError] = useState<unknown>(null);
  const valid = description.length <= CAPABILITY_DESCRIPTION_MAX;

  const save = useApiMutation({
    mutationFn: () =>
      api.skills.update({
        path: { skill: initial.id },
        body: { description, applicable_agents: agents },
      }),
    invalidate: [capKeys.all(tenant)],
    success: t("capabilities:skill.updated"),
    onSuccess: () => onClose(),
  });

  return (
    <Dialog open onOpenChange={(o) => !o && !save.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("capabilities:skill.edit", { name: initial.name })}</DialogTitle>
        </DialogHeader>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}
          <Field>
            <FieldLabel htmlFor="skill-name">{t("capabilities:fields.name")}</FieldLabel>
            <Input id="skill-name" className="font-mono" disabled value={initial.name} />
          </Field>
          <Field>
            <FieldLabel htmlFor="skill-description">
              {t("capabilities:fields.description")}
            </FieldLabel>
            <Input
              id="skill-description"
              maxLength={CAPABILITY_DESCRIPTION_MAX}
              value={description}
              onChange={(e) => setDescription(e.target.value)}
            />
          </Field>
          <AgentPicker
            tenant={tenant}
            capability="skill"
            idPrefix="skill-agent"
            value={agents}
            onChange={setAgents}
          />
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={onClose}>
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
    </Dialog>
  );
}

function SkillCreateDialog({
  tenant,
  projectId,
  defaultTab,
  onClose,
  onCreated,
}: {
  tenant: string;
  projectId?: string;
  defaultTab: SkillCreateTab;
  onClose: () => void;
  onCreated?: (s: Skill) => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const qc = useQueryClient();
  const id = useId();
  const scope = projectId ? "project" : "tenant";

  const [tab, setTab] = useState<SkillCreateTab>(defaultTab);
  const [marketQuery, setMarketQuery] = useState("");

  // Shared delivery settings for URL / Zip / Manual tabs.
  const [agents, setAgents] = useState<AgentKind[]>([]);
  const [mode, setMode] = useState<"default" | "optional">("default");

  // --- URL / Git tab state ---
  const [gitInput, setGitInput] = useState("");
  const [gitSecretId, setGitSecretId] = useState<string>("");
  const [gitProbe, setGitProbe] = useState<ProbeSkillResponse | null>(null);
  const [gitSelected, setGitSelected] = useState<ReadonlySet<string>>(() => new Set());
  const [gitNames, setGitNames] = useState<Record<string, string>>({});
  const [gitResults, setGitResults] = useState<Record<string, ImportItemResult>>({});
  const [gitError, setGitError] = useState<unknown>(null);

  // --- Zip tab state ---
  const zipInputRef = useRef<HTMLInputElement>(null);
  const [zipDragging, setZipDragging] = useState(false);
  const [zipFile, setZipFile] = useState<File | null>(null);
  const [zipProbe, setZipProbe] = useState<ProbeSkillResponse | null>(null);
  const [zipSelected, setZipSelected] = useState<ReadonlySet<string>>(() => new Set());
  const [zipNames, setZipNames] = useState<Record<string, string>>({});
  const [zipResults, setZipResults] = useState<Record<string, ImportItemResult>>({});
  const [zipError, setZipError] = useState<unknown>(null);

  // --- Manual tab state ---
  const [manualName, setManualName] = useState("");
  const [manualDesc, setManualDesc] = useState("");
  const [manualContent, setManualContent] = useState("");
  const [manualError, setManualError] = useState<unknown>(null);

  const secrets = useQuery({
    ...secretsQuery(tenant, {}),
    enabled: tab === "url",
  });
  const mcps = useQuery({
    ...mcpQuery(tenant, projectId),
    enabled: tab === "url",
  });
  const gitSecretOptions = filterGitTokenSecrets(secrets.data?.items, {
    scope,
    projectId,
    preserveId: gitSecretId || undefined,
    excludeIds: gatewayMcpSecretIds(mcps.data?.items),
  });

  const applyProbeSelection = (
    res: ProbeSkillResponse,
    setSel: (s: ReadonlySet<string>) => void,
    setNames: (m: Record<string, string>) => void,
  ) => {
    const names: Record<string, string> = {};
    const sel = new Set<string>();
    for (const c of res.candidates) {
      names[c.path] = c.suggested_name;
      if (!c.conflict) sel.add(c.path);
    }
    setNames(names);
    setSel(sel);
  };

  const probeGitMut = useMutation({
    mutationFn: () =>
      probeSkillSource({
        kind: "git",
        scope,
        projectId,
        source: gitInput.trim(),
        secretId: gitSecretId || undefined,
      }),
    onMutate: () => {
      setGitError(null);
      setGitResults({});
    },
    onSuccess: (res) => {
      setGitProbe(res);
      applyProbeSelection(res, setGitSelected, setGitNames);
    },
    onError: (err) => {
      setGitProbe(null);
      setGitError(err);
    },
  });

  const probeZipMut = useMutation({
    mutationFn: (file: File) => probeSkillSource({ kind: "zip", scope, projectId, file }),
    onMutate: () => {
      setZipError(null);
      setZipResults({});
    },
    onSuccess: (res) => {
      setZipProbe(res);
      applyProbeSelection(res, setZipSelected, setZipNames);
    },
    onError: (err) => {
      setZipProbe(null);
      setZipError(err);
    },
  });

  const handleZipSelect = (f: File | null) => {
    setZipFile(f);
    setZipProbe(null);
    setZipSelected(new Set());
    setZipNames({});
    setZipResults({});
    setZipError(null);
    if (f && f.size <= MAX_ZIP) {
      probeZipMut.mutate(f);
    }
  };

  const importGitMut = useMutation({
    mutationFn: () => {
      if (!gitProbe?.source.url || !gitProbe.source.commit) {
        throw new Error(t("capabilities:skill.import.noCandidates"));
      }
      const picked = gitProbe.candidates.filter((c) => gitSelected.has(c.path));
      return batchImportSkills({
        kind: "git",
        body: {
          scope,
          project_id: projectId,
          mode,
          applicable_agents: agents,
          source: {
            url: gitProbe.source.url,
            ref: gitProbe.source.ref,
            commit: gitProbe.source.commit,
            secret_id: gitSecretId || undefined,
          },
          items: picked.map((c) => ({
            path: c.path,
            name: (gitNames[c.path] ?? c.suggested_name).trim(),
            description: c.description || undefined,
          })),
        },
      });
    },
    onMutate: () => setGitError(null),
    onSuccess: (res) => {
      const map: Record<string, ImportItemResult> = {};
      let created = 0;
      let failed = 0;
      const nextSelected = new Set(gitSelected);
      for (const item of res.items) {
        map[item.path] = item;
        if (item.status === "created") {
          created++;
          nextSelected.delete(item.path);
        } else {
          failed++;
        }
      }
      setGitResults(map);
      setGitSelected(nextSelected);
      if (created > 0) {
        void qc.invalidateQueries({ queryKey: capKeys.all(tenant) });
        toast.add({
          type: failed > 0 ? "info" : "success",
          title: t("capabilities:skill.import.doneSummary", {
            created,
            total: res.items.length,
          }),
        });
      }
      if (failed === 0 && created > 0) {
        onClose();
      }
    },
    onError: (err) => setGitError(err),
  });

  const importZipMut = useMutation({
    mutationFn: () => {
      if (!zipFile || !zipProbe) {
        throw new Error(t("capabilities:skill.import.noCandidates"));
      }
      const picked = zipProbe.candidates.filter((c) => zipSelected.has(c.path));
      return batchImportSkills({
        kind: "zip",
        file: zipFile,
        meta: {
          scope,
          project_id: projectId,
          mode,
          applicable_agents: agents,
          expected_sha256: zipProbe.source.sha256 || undefined,
          items: picked.map((c) => ({
            path: c.path,
            name: (zipNames[c.path] ?? c.suggested_name).trim(),
            description: c.description || undefined,
          })),
        },
      });
    },
    onMutate: () => setZipError(null),
    onSuccess: (res) => {
      const map: Record<string, ImportItemResult> = {};
      let created = 0;
      let failed = 0;
      const nextSelected = new Set(zipSelected);
      for (const item of res.items) {
        map[item.path] = item;
        if (item.status === "created") {
          created++;
          nextSelected.delete(item.path);
        } else {
          failed++;
        }
      }
      setZipResults(map);
      setZipSelected(nextSelected);
      if (created > 0) {
        void qc.invalidateQueries({ queryKey: capKeys.all(tenant) });
        toast.add({
          type: failed > 0 ? "info" : "success",
          title: t("capabilities:skill.import.doneSummary", {
            created,
            total: res.items.length,
          }),
        });
      }
      if (failed === 0 && created > 0) {
        onClose();
      }
    },
    onError: (err) => setZipError(err),
  });

  const manualCreate = useApiMutation({
    mutationFn: () =>
      api.skills.create({
        body: {
          scope,
          project_id: projectId,
          name: manualName.trim(),
          description: manualDesc,
          content: manualContent,
          applicable_agents: agents,
          mode,
        },
      }),
    invalidate: [capKeys.all(tenant)],
    success: (s) =>
      s.current_version > 0
        ? t("capabilities:skill.createdReady")
        : t("capabilities:skill.created"),
    onSuccess: (s) => {
      onClose();
      onCreated?.(s);
    },
  });

  const gitSelectionValidation = validateSelection(
    gitProbe?.candidates ?? [],
    gitSelected,
    gitNames,
  );
  const zipSelectionValidation = validateSelection(
    zipProbe?.candidates ?? [],
    zipSelected,
    zipNames,
  );

  const zipTooBig = zipFile !== null && zipFile.size > MAX_ZIP;
  const contentTooBig = byteLength(manualContent) > MAX_CONTENT_BYTES;
  const manualValid =
    CAPABILITY_NAME_RE.test(manualName.trim()) &&
    manualDesc.length <= CAPABILITY_DESCRIPTION_MAX &&
    !contentTooBig;

  const busy =
    probeGitMut.isPending ||
    probeZipMut.isPending ||
    importGitMut.isPending ||
    importZipMut.isPending ||
    manualCreate.isPending;

  const showMarketShortcut = gitInput.trim() !== "" && !looksLikeSkillSource(gitInput);
  const manualDirty =
    manualName.trim() !== "" || manualDesc.trim() !== "" || manualContent.trim() !== "";
  const closeGuard = useDirtyGuard({
    dirty: manualDirty,
    onClose,
    blocked: busy,
  });

  const resetGitProbe = () => {
    setGitProbe(null);
    setGitSelected(new Set());
    setGitNames({});
    setGitResults({});
    setGitError(null);
  };

  return (
    <Dialog open onOpenChange={closeGuard.onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{t("capabilities:skill.create")}</DialogTitle>
        </DialogHeader>
        <Tabs value={tab} onValueChange={(v) => setTab(v as SkillCreateTab)}>
          <TabsList className="w-full">
            <TabsTrigger value="url">{t("capabilities:skill.tabs.url")}</TabsTrigger>
            <TabsTrigger value="zip">{t("capabilities:skill.tabs.zip")}</TabsTrigger>
            <TabsTrigger value="market">{t("capabilities:skill.tabs.market")}</TabsTrigger>
            <TabsTrigger value="manual">{t("capabilities:skill.tabs.manual")}</TabsTrigger>
          </TabsList>

          {/* Tab 1: URL / Git */}
          <TabsContent value="url" className="pt-4">
            <div className="flex max-h-[60vh] flex-col gap-4 overflow-y-auto pr-1">
              {gitError ? <ErrorAlert error={gitError} /> : null}
              <FieldGroup>
                <Field>
                  <FieldLabel htmlFor={`${id}-git-input`}>
                    {t("capabilities:skill.import.urlLabel")}
                  </FieldLabel>
                  <div className="flex gap-2">
                    <Input
                      id={`${id}-git-input`}
                      className="flex-1 font-mono text-xs"
                      placeholder={t("capabilities:skill.import.urlPlaceholder")}
                      value={gitInput}
                      disabled={probeGitMut.isPending || importGitMut.isPending}
                      onChange={(e) => {
                        setGitInput(e.target.value);
                        if (gitProbe) resetGitProbe();
                      }}
                      onKeyDown={(e) => {
                        if (e.key === "Enter" && gitInput.trim() && !probeGitMut.isPending) {
                          e.preventDefault();
                          probeGitMut.mutate();
                        }
                      }}
                    />
                    <Button
                      type="button"
                      variant="secondary"
                      disabled={!gitInput.trim() || probeGitMut.isPending || importGitMut.isPending}
                      onClick={() => probeGitMut.mutate()}
                    >
                      {probeGitMut.isPending ? (
                        <Spinner data-icon="inline-start" />
                      ) : (
                        <SearchIcon data-icon="inline-start" />
                      )}
                      {t("capabilities:skill.import.probe")}
                    </Button>
                  </div>
                  <FieldDescription>{t("capabilities:skill.import.urlHelp")}</FieldDescription>
                  {showMarketShortcut ? (
                    <button
                      type="button"
                      className="mt-1 inline-flex w-fit items-center gap-1 text-xs font-medium text-primary hover:underline"
                      onClick={() => {
                        setMarketQuery(gitInput.trim());
                        setTab("market");
                      }}
                    >
                      <SparklesIcon className="size-3.5" />
                      {t("capabilities:skill.import.tryMarketSearch", { q: gitInput.trim() })}
                    </button>
                  ) : null}
                </Field>

                <Field>
                  <FieldLabel>{t("capabilities:version.token")}</FieldLabel>
                  <OptionSelect
                    label={t("capabilities:version.token")}
                    value={gitSecretId || NO_SECRET}
                    disabled={probeGitMut.isPending || importGitMut.isPending}
                    options={[
                      { value: NO_SECRET, label: t("capabilities:version.public") },
                      ...gitSecretOptions.map((s) => ({ value: s.id, label: s.name })),
                    ]}
                    onChange={(v) => {
                      setGitSecretId(v === NO_SECRET ? "" : v);
                      if (gitProbe) resetGitProbe();
                    }}
                  />
                </Field>
              </FieldGroup>

              {gitProbe ? (
                <div className="flex flex-col gap-4">
                  <div className="flex flex-wrap items-center gap-2 rounded-lg border bg-muted/30 px-3 py-2 text-xs text-muted-foreground">
                    <FolderGit2Icon className="size-3.5 shrink-0" />
                    <span className="truncate font-mono text-foreground">
                      {gitProbe.source.url}
                    </span>
                    {gitProbe.source.ref ? (
                      <Badge variant="outline" className="font-mono text-[10px]">
                        {gitProbe.source.ref}
                      </Badge>
                    ) : null}
                    {gitProbe.source.commit ? (
                      <span className="font-mono text-[11px]">
                        @{gitProbe.source.commit.slice(0, 8)}
                      </span>
                    ) : null}
                  </div>

                  {gitProbe.truncated ? (
                    <Alert>
                      <TriangleAlertIcon />
                      <AlertDescription>
                        {t("capabilities:skill.import.truncatedNotice")}
                      </AlertDescription>
                    </Alert>
                  ) : null}

                  <SkillCandidateList
                    idPrefix={`${id}-git`}
                    candidates={gitProbe.candidates}
                    selectedPaths={gitSelected}
                    customNames={gitNames}
                    duplicateNames={gitSelectionValidation.duplicates}
                    results={gitResults}
                    disabled={importGitMut.isPending}
                    onToggle={(path, on) =>
                      setGitSelected((prev) => {
                        const next = new Set(prev);
                        if (on) next.add(path);
                        else next.delete(path);
                        return next;
                      })
                    }
                    onSelectAll={() =>
                      setGitSelected(
                        new Set(gitProbe.candidates.filter((c) => !c.conflict).map((c) => c.path)),
                      )
                    }
                    onClearAll={() => setGitSelected(new Set())}
                    onNameChange={(path, val) => setGitNames((prev) => ({ ...prev, [path]: val }))}
                  />

                  {gitProbe.candidates.length > 0 ? (
                    <DeliveryFields
                      tenant={tenant}
                      idPrefix={`${id}-git-agent`}
                      agents={agents}
                      mode={mode}
                      onAgentsChange={setAgents}
                      onModeChange={setMode}
                    />
                  ) : null}
                </div>
              ) : null}
            </div>
          </TabsContent>

          {/* Tab 2: Upload Zip */}
          <TabsContent value="zip" className="pt-4">
            <div className="flex max-h-[60vh] flex-col gap-4 overflow-y-auto pr-1">
              {zipError ? <ErrorAlert error={zipError} /> : null}
              <Field data-invalid={zipTooBig}>
                <input
                  ref={zipInputRef}
                  type="file"
                  accept=".zip,application/zip"
                  className="sr-only"
                  aria-label={t("capabilities:version.chooseZip")}
                  onChange={(e) => handleZipSelect(e.target.files?.[0] ?? null)}
                />
                <button
                  type="button"
                  disabled={probeZipMut.isPending || importZipMut.isPending}
                  className={cn(
                    "flex w-full cursor-pointer flex-col items-center justify-center gap-2 rounded-lg border border-dashed p-6 text-center transition-colors outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50",
                    zipDragging
                      ? "border-primary bg-primary/10"
                      : "border-border hover:border-primary/60 hover:bg-muted/40",
                  )}
                  onClick={() => zipInputRef.current?.click()}
                  onDragOver={(e) => {
                    e.preventDefault();
                    setZipDragging(true);
                  }}
                  onDragLeave={() => setZipDragging(false)}
                  onDrop={(e) => {
                    e.preventDefault();
                    setZipDragging(false);
                    handleZipSelect(e.dataTransfer.files[0] ?? null);
                  }}
                >
                  {probeZipMut.isPending ? (
                    <Spinner className="size-6" />
                  ) : (
                    <FileArchiveIcon className="size-6 text-muted-foreground" />
                  )}
                  <span className="text-sm font-medium">
                    {zipFile ? zipFile.name : t("capabilities:version.chooseZip")}
                  </span>
                  {zipFile ? (
                    <span className="text-xs text-muted-foreground">
                      {formatBytes(zipFile.size)}
                    </span>
                  ) : null}
                </button>
                <FieldDescription>{t("capabilities:skill.import.zipHelp")}</FieldDescription>
                {zipTooBig ? <FieldError>{t("capabilities:version.tooBig")}</FieldError> : null}
              </Field>

              {zipProbe ? (
                <div className="flex flex-col gap-4">
                  {zipProbe.truncated ? (
                    <Alert>
                      <TriangleAlertIcon />
                      <AlertDescription>
                        {t("capabilities:skill.import.truncatedNotice")}
                      </AlertDescription>
                    </Alert>
                  ) : null}

                  <SkillCandidateList
                    idPrefix={`${id}-zip`}
                    candidates={zipProbe.candidates}
                    selectedPaths={zipSelected}
                    customNames={zipNames}
                    duplicateNames={zipSelectionValidation.duplicates}
                    results={zipResults}
                    disabled={importZipMut.isPending}
                    onToggle={(path, on) =>
                      setZipSelected((prev) => {
                        const next = new Set(prev);
                        if (on) next.add(path);
                        else next.delete(path);
                        return next;
                      })
                    }
                    onSelectAll={() =>
                      setZipSelected(
                        new Set(zipProbe.candidates.filter((c) => !c.conflict).map((c) => c.path)),
                      )
                    }
                    onClearAll={() => setZipSelected(new Set())}
                    onNameChange={(path, val) => setZipNames((prev) => ({ ...prev, [path]: val }))}
                  />

                  {zipProbe.candidates.length > 0 ? (
                    <DeliveryFields
                      tenant={tenant}
                      idPrefix={`${id}-zip-agent`}
                      agents={agents}
                      mode={mode}
                      onAgentsChange={setAgents}
                      onModeChange={setMode}
                    />
                  ) : null}
                </div>
              ) : null}
            </div>
          </TabsContent>

          {/* Tab 3: Marketplace Search */}
          <TabsContent value="market" className="pt-4">
            <CapabilityDiscoverSection
              tenant={tenant}
              projectId={projectId}
              kind="skill"
              initialQuery={marketQuery}
              compact
              onInstalled={onClose}
            />
          </TabsContent>

          {/* Tab 4: Manual Create */}
          <TabsContent value="manual" className="pt-4">
            <div className="flex max-h-[60vh] flex-col gap-4 overflow-y-auto pr-1">
              <FieldGroup>
                {manualError ? <ErrorAlert error={manualError} /> : null}
                <Field
                  data-invalid={manualName !== "" && !CAPABILITY_NAME_RE.test(manualName.trim())}
                >
                  <FieldLabel htmlFor="skill-name">{t("capabilities:fields.name")}</FieldLabel>
                  <Input
                    id="skill-name"
                    className="font-mono"
                    placeholder="code-review"
                    value={manualName}
                    onChange={(e) => setManualName(e.target.value)}
                  />
                  <FieldDescription>{t("capabilities:skill.nameHelp")}</FieldDescription>
                </Field>
                <Field>
                  <FieldLabel htmlFor="skill-description">
                    {t("capabilities:fields.description")}
                  </FieldLabel>
                  <Input
                    id="skill-description"
                    maxLength={CAPABILITY_DESCRIPTION_MAX}
                    value={manualDesc}
                    onChange={(e) => setManualDesc(e.target.value)}
                  />
                </Field>
                <Field data-invalid={contentTooBig}>
                  <FieldLabel htmlFor="skill-content">
                    {t("capabilities:skill.contentLabel")}
                  </FieldLabel>
                  <Textarea
                    id="skill-content"
                    rows={6}
                    className="font-mono text-xs"
                    placeholder={t("capabilities:skill.contentPlaceholder")}
                    value={manualContent}
                    onChange={(e) => setManualContent(e.target.value)}
                  />
                  <FieldDescription>{t("capabilities:skill.contentHelp")}</FieldDescription>
                  {contentTooBig ? (
                    <FieldError>{t("capabilities:skill.contentTooBig")}</FieldError>
                  ) : null}
                </Field>
                <DeliveryFields
                  tenant={tenant}
                  idPrefix="skill-agent"
                  agents={agents}
                  mode={mode}
                  onAgentsChange={setAgents}
                  onModeChange={setMode}
                />
              </FieldGroup>
            </div>
          </TabsContent>
        </Tabs>

        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={closeGuard.requestClose}>
            {tab === "market" ? t("common:actions.close") : t("common:actions.cancel")}
          </Button>
          {tab === "url" ? (
            <Button
              disabled={!gitSelectionValidation.valid || importGitMut.isPending || !gitProbe}
              onClick={() => importGitMut.mutate()}
            >
              {importGitMut.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("capabilities:skill.import.installCount", { count: gitSelected.size })}
            </Button>
          ) : tab === "zip" ? (
            <Button
              disabled={!zipSelectionValidation.valid || importZipMut.isPending || !zipProbe}
              onClick={() => importZipMut.mutate()}
            >
              {importZipMut.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("capabilities:skill.import.installCount", { count: zipSelected.size })}
            </Button>
          ) : tab === "manual" ? (
            <Button
              disabled={!manualValid || manualCreate.isPending}
              onClick={() => {
                setManualError(null);
                manualCreate.mutate(undefined, { onError: setManualError });
              }}
            >
              {manualCreate.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...closeGuard.confirmProps} />
    </Dialog>
  );
}

function DeliveryFields({
  tenant,
  idPrefix,
  agents,
  mode,
  onAgentsChange,
  onModeChange,
}: {
  tenant: string;
  idPrefix: string;
  agents: AgentKind[];
  mode: "default" | "optional";
  onAgentsChange: (a: AgentKind[]) => void;
  onModeChange: (m: "default" | "optional") => void;
}) {
  const { t } = useTranslation(["capabilities"]);
  return (
    <>
      <AgentPicker
        tenant={tenant}
        capability="skill"
        idPrefix={idPrefix}
        value={agents}
        onChange={onAgentsChange}
      />
      <Field>
        <FieldLabel>{t("capabilities:fields.mode")}</FieldLabel>
        <ToggleGroup
          variant="outline"
          size="sm"
          aria-label={t("capabilities:fields.mode")}
          value={[mode]}
          onValueChange={(v) => v[0] && onModeChange(v[0] as "default" | "optional")}
        >
          <ToggleGroupItem value="default">{t("capabilities:modes.default")}</ToggleGroupItem>
          <ToggleGroupItem value="optional">{t("capabilities:modes.optional")}</ToggleGroupItem>
        </ToggleGroup>
        <FieldDescription>{t("capabilities:modeHelp")}</FieldDescription>
      </Field>
    </>
  );
}

function validateSelection(
  candidates: readonly ProbeSkillCandidate[],
  selectedPaths: ReadonlySet<string>,
  customNames: Record<string, string>,
): { valid: boolean; duplicates: Set<string> } {
  const counts = new Map<string, number>();
  let allValid = selectedPaths.size > 0;
  for (const c of candidates) {
    if (!selectedPaths.has(c.path)) continue;
    const name = (customNames[c.path] ?? c.suggested_name).trim();
    if (!CAPABILITY_NAME_RE.test(name)) {
      allValid = false;
    } else {
      counts.set(name, (counts.get(name) ?? 0) + 1);
    }
  }
  const duplicates = new Set<string>();
  for (const [k, v] of counts) {
    if (v > 1) {
      duplicates.add(k);
      allValid = false;
    }
  }
  return { valid: allValid, duplicates };
}

function SkillCandidateList({
  idPrefix,
  candidates,
  selectedPaths,
  customNames,
  duplicateNames,
  results,
  disabled,
  onToggle,
  onSelectAll,
  onClearAll,
  onNameChange,
}: {
  idPrefix: string;
  candidates: readonly ProbeSkillCandidate[];
  selectedPaths: ReadonlySet<string>;
  customNames: Record<string, string>;
  duplicateNames: ReadonlySet<string>;
  results: Record<string, ImportItemResult>;
  disabled?: boolean;
  onToggle: (path: string, checked: boolean) => void;
  onSelectAll: () => void;
  onClearAll: () => void;
  onNameChange: (path: string, name: string) => void;
}) {
  const { t } = useTranslation(["capabilities"]);
  const [filter, setFilter] = useState("");

  const filterTerm = filter.trim().toLowerCase();
  const filtered = filterTerm
    ? candidates.filter((c) =>
        `${c.name} ${c.suggested_name} ${c.description} ${c.path}`
          .toLowerCase()
          .includes(filterTerm),
      )
    : candidates;

  if (candidates.length === 0) {
    return (
      <Alert>
        <TriangleAlertIcon />
        <AlertDescription>{t("capabilities:skill.import.noCandidates")}</AlertDescription>
      </Alert>
    );
  }

  const nonConflict = candidates.filter((c) => !c.conflict);
  const allFreshSelected =
    nonConflict.length > 0 && nonConflict.every((c) => selectedPaths.has(c.path));

  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs text-muted-foreground">
          {t("capabilities:skill.import.foundCount", {
            selected: selectedPaths.size,
            total: candidates.length,
          })}
        </span>
        {candidates.length > 1 ? (
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={disabled}
            onClick={allFreshSelected ? onClearAll : onSelectAll}
          >
            {allFreshSelected
              ? t("capabilities:skill.import.selectNone")
              : t("capabilities:skill.import.selectAll")}
          </Button>
        ) : null}
      </div>

      {candidates.length > 8 ? (
        <Input
          placeholder={t("capabilities:skill.import.filterPlaceholder")}
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
        />
      ) : null}

      {duplicateNames.size > 0 ? (
        <Alert variant="destructive">
          <TriangleAlertIcon />
          <AlertDescription>
            {t("capabilities:skill.import.duplicateNames", {
              names: [...duplicateNames].join(", "),
            })}
          </AlertDescription>
        </Alert>
      ) : null}

      <div className="flex max-h-60 flex-col divide-y overflow-y-auto rounded-lg border">
        {filtered.map((c) => {
          const checked = selectedPaths.has(c.path);
          const targetName = customNames[c.path] ?? c.suggested_name;
          const trimmed = targetName.trim();
          const nameInvalid =
            checked && (!CAPABILITY_NAME_RE.test(trimmed) || duplicateNames.has(trimmed));
          const result = results[c.path];
          const isCreated = result?.status === "created";
          return (
            <div key={c.path} className="flex items-start gap-3 p-3">
              <Checkbox
                id={`${idPrefix}-${c.path}`}
                checked={checked}
                disabled={disabled || isCreated}
                onCheckedChange={(on) => onToggle(c.path, Boolean(on))}
              />
              <div className="flex min-w-0 flex-1 flex-col gap-1">
                <div className="flex flex-wrap items-center gap-2">
                  <label
                    htmlFor={`${idPrefix}-${c.path}`}
                    className="cursor-pointer text-sm font-medium"
                  >
                    {c.name || c.suggested_name}
                  </label>
                  {c.path && c.path !== "." ? (
                    <span className="truncate font-mono text-[11px] text-muted-foreground">
                      {c.path}
                    </span>
                  ) : null}
                  {c.conflict && !isCreated ? (
                    <Badge variant="outline" className="text-[10px]">
                      {t("capabilities:skill.import.conflictBadge")}
                    </Badge>
                  ) : null}
                  {c.frontmatter_error ? (
                    <Badge variant="outline" className="text-[10px]">
                      {t("capabilities:skill.import.frontmatterWarning")}
                    </Badge>
                  ) : null}
                  {result?.status === "created" ? (
                    <Badge variant="secondary" className="gap-1 text-[10px]">
                      <CheckCircle2Icon className="size-3" />
                      {t("capabilities:skill.import.statusCreated")}
                    </Badge>
                  ) : result ? (
                    <Badge variant="destructive" className="gap-1 text-[10px]">
                      <XCircleIcon className="size-3" />
                      {result.error ||
                        (result.status === "exists"
                          ? t("capabilities:skill.import.statusExists")
                          : t("capabilities:skill.import.statusFailed"))}
                    </Badge>
                  ) : null}
                </div>
                {c.description ? (
                  <p className="line-clamp-2 text-xs text-muted-foreground">{c.description}</p>
                ) : null}
                {checked && !isCreated ? (
                  <Input
                    aria-label={t("capabilities:skill.import.targetName", {
                      name: c.name || c.suggested_name,
                    })}
                    className="mt-1 h-7 max-w-64 font-mono text-xs"
                    aria-invalid={nameInvalid}
                    value={targetName}
                    disabled={disabled}
                    onChange={(e) => onNameChange(c.path, e.target.value)}
                  />
                ) : null}
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}
