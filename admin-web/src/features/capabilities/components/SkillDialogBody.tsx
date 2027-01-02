import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { FolderGit2Icon, SearchIcon, TriangleAlertIcon } from "~/components/icons";
import { type ComponentProps, useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ArchiveDropzone } from "~/components/ArchiveDropzone";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyChunkBoundary, type LazyChunkLoader } from "~/components/LazyChunkBoundary";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { Alert, AlertDescription } from "~/components/ui/alert";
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
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import {
  batchImportSkills,
  capKeys,
  type ImportSkillsResponse,
  mcpQuery,
  type ProbeSkillResponse,
  probeSkillSource,
} from "~/features/capabilities/api";
import type { AgentKind } from "~/features/capabilities/components/AgentPicker";
import type { CapabilityDiscoverSection } from "~/features/capabilities/components/CapabilityDiscoverSection";
import {
  DeliveryFields,
  SkillCandidateList,
  validateSelection,
} from "~/features/capabilities/components/SkillCreateParts";
import type {
  SkillCreateTab,
  SkillDialogProps,
} from "~/features/capabilities/components/SkillDialog";
import {
  CAPABILITY_DESCRIPTION_MAX,
  CAPABILITY_NAME_RE,
  exceedsUtf8ByteLimit,
} from "~/features/capabilities/limits";
import { filterGitTokenSecrets, gatewayMcpSecretIds } from "~/features/capabilities/secretFilter";
import { secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

const loadCapabilityDiscoverSection: LazyChunkLoader<
  ComponentProps<typeof CapabilityDiscoverSection>
> = () =>
  import("~/features/capabilities/components/CapabilityDiscoverSection").then((m) => ({
    default: m.CapabilityDiscoverSection,
  }));

const loadSkillEditDialog = () =>
  import("~/features/capabilities/components/SkillEditDialog").then((m) => ({
    default: m.SkillEditDialog,
  }));

type Skill = components["schemas"]["Skill"];
type ImportItemResult = components["schemas"]["ImportSkillItemResult"];

const MAX_ZIP = 10 * 1024 * 1024;
const MAX_CONTENT_BYTES = 512 * 1024;
const NO_SECRET = "__none__";
const EMPTY_VALIDATION: { valid: boolean; duplicates: Set<string> } = {
  valid: false,
  duplicates: new Set(),
};

function looksLikeSkillSource(raw: string): boolean {
  const s = raw.trim();
  if (!s) return true;
  if (/^https?:\/\//i.test(s)) return true;
  if (/^(npx|pnpm|bunx)\s+/i.test(s)) return true;
  if (/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+/.test(s)) return true;
  return false;
}

export function SkillDialogBody({
  tenant,
  projectId,
  initial,
  defaultTab = "url",
  onClose,
  onCreated,
}: SkillDialogProps) {
  if (initial) {
    return (
      <LazyDialogBoundary
        load={loadSkillEditDialog}
        componentProps={{ tenant, initial, onClose }}
        onClose={onClose}
      />
    );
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

  const [agents, setAgents] = useState<AgentKind[]>([]);
  const [mode, setMode] = useState<"default" | "optional">("default");

  const [gitInput, setGitInput] = useState("");
  const [gitSecretId, setGitSecretId] = useState<string>("");
  const [gitProbe, setGitProbe] = useState<ProbeSkillResponse | null>(null);
  const [gitSelected, setGitSelected] = useState<ReadonlySet<string>>(() => new Set());
  const [gitNames, setGitNames] = useState<Record<string, string>>({});
  const [gitResults, setGitResults] = useState<Record<string, ImportItemResult>>({});
  const [gitError, setGitError] = useState<unknown>(null);

  const [zipFile, setZipFile] = useState<File | null>(null);
  const [zipProbe, setZipProbe] = useState<ProbeSkillResponse | null>(null);
  const [zipSelected, setZipSelected] = useState<ReadonlySet<string>>(() => new Set());
  const [zipNames, setZipNames] = useState<Record<string, string>>({});
  const [zipResults, setZipResults] = useState<Record<string, ImportItemResult>>({});
  const [zipError, setZipError] = useState<unknown>(null);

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
        tenant,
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
    mutationFn: (file: File) => probeSkillSource({ tenant, kind: "zip", scope, projectId, file }),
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

  const handleImportSuccess = (
    res: ImportSkillsResponse,
    selected: ReadonlySet<string>,
    setSelected: (next: ReadonlySet<string>) => void,
    setResults: React.Dispatch<React.SetStateAction<Record<string, ImportItemResult>>>,
  ) => {
    const map: Record<string, ImportItemResult> = {};
    let created = 0;
    let failed = 0;
    const nextSelected = new Set(selected);
    for (const item of res.items) {
      map[item.path] = item;
      if (item.status === "created") {
        created++;
        nextSelected.delete(item.path);
      } else {
        failed++;
      }
    }
    setResults((prev) => ({ ...prev, ...map }));
    setSelected(nextSelected);
    if (created > 0) {
      void qc.invalidateQueries({ queryKey: capKeys.kind(tenant, "skill") });
      void qc.invalidateQueries({ queryKey: capKeys.assignmentLists(tenant) });
      void qc.invalidateQueries({ queryKey: capKeys.marketplace(tenant) });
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
  };

  const importGitMut = useMutation({
    mutationFn: () => {
      if (!gitProbe?.source.url || !gitProbe.source.commit) {
        throw new Error(t("capabilities:skill.import.noCandidates"));
      }
      const picked = gitProbe.candidates.filter(
        (c) => gitSelected.has(c.path) && gitResults[c.path]?.status !== "created",
      );
      return batchImportSkills({
        tenant,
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
    onSuccess: (res) => handleImportSuccess(res, gitSelected, setGitSelected, setGitResults),
    onError: (err) => setGitError(err),
  });

  const importZipMut = useMutation({
    mutationFn: () => {
      if (!zipFile || !zipProbe) {
        throw new Error(t("capabilities:skill.import.noCandidates"));
      }
      const picked = zipProbe.candidates.filter(
        (c) => zipSelected.has(c.path) && zipResults[c.path]?.status !== "created",
      );
      return batchImportSkills({
        tenant,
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
    onSuccess: (res) => handleImportSuccess(res, zipSelected, setZipSelected, setZipResults),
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
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    invalidate: [
      capKeys.kind(tenant, "skill"),
      capKeys.assignmentLists(tenant),
      capKeys.marketplace(tenant),
    ],
    success: (s) =>
      s.current_version > 0
        ? t("capabilities:skill.createdReady")
        : t("capabilities:skill.created"),
    onSuccess: (s) => {
      onClose();
      onCreated?.(s);
    },
    toastError: false,
  });

  const gitSelectionValidation =
    tab === "url" && gitProbe
      ? validateSelection(gitProbe.candidates, gitSelected, gitNames)
      : EMPTY_VALIDATION;
  const zipSelectionValidation =
    tab === "zip" && zipProbe
      ? validateSelection(zipProbe.candidates, zipSelected, zipNames)
      : EMPTY_VALIDATION;

  const zipTooBig = zipFile !== null && zipFile.size > MAX_ZIP;
  const contentTooBig = tab === "manual" && exceedsUtf8ByteLimit(manualContent, MAX_CONTENT_BYTES);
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

  const renderProbeResult = ({
    source,
    idPrefix,
    selected,
    names,
    duplicates,
    results,
    disabled,
    setSelected,
    setNames,
    header,
  }: {
    source: ProbeSkillResponse;
    idPrefix: string;
    selected: ReadonlySet<string>;
    names: Record<string, string>;
    duplicates: ReadonlySet<string>;
    results: Record<string, ImportItemResult>;
    disabled: boolean;
    setSelected: React.Dispatch<React.SetStateAction<ReadonlySet<string>>>;
    setNames: React.Dispatch<React.SetStateAction<Record<string, string>>>;
    header?: React.ReactNode;
  }) => (
    <div className="flex flex-col gap-4">
      {header}
      {source.truncated ? (
        <Alert>
          <TriangleAlertIcon />
          <AlertDescription>{t("capabilities:skill.import.truncatedNotice")}</AlertDescription>
        </Alert>
      ) : null}

      <SkillCandidateList
        idPrefix={idPrefix}
        candidates={source.candidates}
        selectedPaths={selected}
        customNames={names}
        duplicateNames={duplicates}
        results={results}
        disabled={disabled}
        onToggle={(path, on) => {
          if (results[path]?.status === "created") return;
          setSelected((prev) => {
            const next = new Set(prev);
            if (on) next.add(path);
            else next.delete(path);
            return next;
          });
        }}
        onSelectAll={() =>
          setSelected(
            new Set(
              source.candidates
                .filter((c) => !c.conflict && results[c.path]?.status !== "created")
                .map((c) => c.path),
            ),
          )
        }
        onClearAll={() => setSelected(new Set())}
        onNameChange={(path, val) => setNames((prev) => ({ ...prev, [path]: val }))}
      />

      {source.candidates.length > 0 ? (
        <DeliveryFields
          tenant={tenant}
          idPrefix={`${idPrefix}-agent`}
          agents={agents}
          mode={mode}
          onAgentsChange={setAgents}
          onModeChange={setMode}
        />
      ) : null}
    </div>
  );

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
                      <SearchIcon className="size-3.5" />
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

              {gitProbe
                ? renderProbeResult({
                    source: gitProbe,
                    idPrefix: `${id}-git`,
                    selected: gitSelected,
                    names: gitNames,
                    duplicates: gitSelectionValidation.duplicates,
                    results: gitResults,
                    disabled: importGitMut.isPending,
                    setSelected: setGitSelected,
                    setNames: setGitNames,
                    header: (
                      <div className="flex flex-wrap items-center gap-2 rounded-lg border bg-muted/30 px-3 py-2 text-xs text-muted-foreground">
                        <FolderGit2Icon className="size-3.5 shrink-0" />
                        <span className="truncate font-mono text-foreground">
                          {gitProbe.source.url}
                        </span>
                        {gitProbe.source.ref ? (
                          <Badge variant="outline" className="font-mono text-xs">
                            {gitProbe.source.ref}
                          </Badge>
                        ) : null}
                        {gitProbe.source.commit ? (
                          <span className="font-mono text-xs">
                            @{gitProbe.source.commit.slice(0, 8)}
                          </span>
                        ) : null}
                      </div>
                    ),
                  })
                : null}
            </div>
          </TabsContent>

          <TabsContent value="zip" className="pt-4">
            <div className="flex max-h-[60vh] flex-col gap-4 overflow-y-auto pr-1">
              {zipError ? <ErrorAlert error={zipError} /> : null}
              <ArchiveDropzone
                file={zipFile}
                onFileSelect={handleZipSelect}
                accept=".zip,application/zip"
                label={t("capabilities:version.chooseZip")}
                help={t("capabilities:skill.import.zipHelp")}
                error={zipTooBig ? t("capabilities:version.tooBig") : undefined}
                invalid={zipTooBig}
                disabled={probeZipMut.isPending || importZipMut.isPending}
                loading={probeZipMut.isPending}
              />

              {zipProbe
                ? renderProbeResult({
                    source: zipProbe,
                    idPrefix: `${id}-zip`,
                    selected: zipSelected,
                    names: zipNames,
                    duplicates: zipSelectionValidation.duplicates,
                    results: zipResults,
                    disabled: importZipMut.isPending,
                    setSelected: setZipSelected,
                    setNames: setZipNames,
                  })
                : null}
            </div>
          </TabsContent>

          <TabsContent value="market" className="pt-4">
            {tab === "market" ? (
              <LazyChunkBoundary
                load={loadCapabilityDiscoverSection}
                fallback={<Skeleton className="h-64 w-full" />}
                componentProps={{
                  tenant,
                  projectId,
                  kind: "skill",
                  initialQuery: marketQuery,
                  compact: true,
                  onInstalled: onClose,
                }}
              />
            ) : null}
          </TabsContent>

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
                    className="field-sizing-fixed max-h-64 overflow-y-auto font-mono text-xs"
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
