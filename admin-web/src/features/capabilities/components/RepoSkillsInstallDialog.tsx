import type { components } from "@opengent/sdk";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { FolderGit2Icon, InfoIcon } from "~/components/icons";
import { useEffect, useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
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
import { Field, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import {
  batchImportSkills,
  capKeys,
  type ProbeSkillCandidate,
  probeSkillSource,
} from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import type { MarketplaceItem } from "~/features/capabilities/components/MarketplaceInstallDialog";
import {
  SkillCandidateList,
  validateSelection,
} from "~/features/capabilities/components/SkillCreateParts";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { DEFAULT_BULK_CONCURRENCY, mapWithConcurrency } from "~/lib/concurrency";

type ImportItemResult = components["schemas"]["ImportSkillItemResult"];

export type SkillRepoGroup = {
  kind: "repo";
  repo: string;
  items: MarketplaceItem[];
  totalInstalls: number;
};

async function installMarketplaceSkills(args: {
  picked: ProbeSkillCandidate[];
  customNames: Record<string, string>;
  projectId?: string;
  mode: "default" | "optional";
  agents: AgentKind[];
  targetTenant: string;
}): Promise<ImportItemResult[]> {
  return mapWithConcurrency(
    args.picked,
    DEFAULT_BULK_CONCURRENCY,
    async (c): Promise<ImportItemResult> => {
      const itemId = c.path.slice(2);
      const targetName = (args.customNames[c.path] ?? c.suggested_name).trim();
      try {
        await api.capabilities.installMarketplaceItem({
          body: {
            id: itemId,
            scope: args.projectId ? "project" : "tenant",
            project_id: args.projectId,
            name: targetName,
            mode: args.mode,
            applicable_agents: args.agents,
          },
          headers: { "X-OpenGent-Tenant": args.targetTenant },
        });
        return { path: c.path, name: targetName, status: "created" };
      } catch (e) {
        return {
          path: c.path,
          name: targetName,
          status: "failed",
          error: e instanceof Error ? e.message : String(e),
        };
      }
    },
  );
}

export function RepoSkillsInstallDialog({
  tenant,
  projectId,
  group,
  onClose,
  onInstalled,
}: {
  tenant: string;
  projectId?: string;
  group: SkillRepoGroup;
  onClose: () => void;
  onInstalled?: () => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const qc = useQueryClient();
  const id = useId();
  const [agents, setAgents] = useState<AgentKind[]>([]);
  const [mode, setMode] = useState<"default" | "optional">("default");
  const [probed, setProbed] = useState<{
    url: string;
    ref?: string;
    commit: string;
    candidates: ProbeSkillCandidate[];
  } | null>(null);
  const [probeError, setProbeError] = useState<string>("");
  const [probing, setProbing] = useState(true);
  const [selected, setSelected] = useState<ReadonlySet<string>>(
    () => new Set(group.items.filter((x) => !x.installed).map((x) => `m:${x.id}`)),
  );
  const [customNames, setCustomNames] = useState<Record<string, string>>({});
  const [results, setResults] = useState<Record<string, ImportItemResult>>({});

  useEffect(() => {
    let active = true;
    void probeSkillSource({
      tenant,
      kind: "git",
      scope: projectId ? "project" : "tenant",
      projectId,
      source: group.repo,
    })
      .then((res) => {
        if (!active) return;
        if (res.source.url && res.source.commit && res.candidates.length > 0) {
          setProbed({
            url: res.source.url,
            ref: res.source.ref,
            commit: res.source.commit,
            candidates: res.candidates,
          });
          const wantedIds = new Set(
            group.items
              .filter((x) => !x.installed)
              .map((x) => (x.skill_id ?? x.suggested_name).toLowerCase()),
          );
          const nextPick = new Set<string>();
          for (const c of res.candidates) {
            if (c.conflict) continue;
            if (
              wantedIds.has(c.name.toLowerCase()) ||
              wantedIds.has(c.suggested_name.toLowerCase()) ||
              wantedIds.has((c.path.split("/").pop() ?? "").toLowerCase())
            ) {
              nextPick.add(c.path);
            }
          }
          if (nextPick.size === 0 && res.candidates.length <= 3) {
            for (const c of res.candidates) {
              if (!c.conflict) nextPick.add(c.path);
            }
          }
          setSelected(nextPick);
        } else {
          setProbeError(t("capabilities:skill.import.noCandidates"));
        }
      })
      .catch((err) => {
        if (!active) return;
        setProbeError(err instanceof Error ? err.message : String(err));
      })
      .finally(() => {
        if (active) setProbing(false);
      });
    return () => {
      active = false;
    };
  }, [group.items, group.repo, projectId, t, tenant]);

  const candidates: ProbeSkillCandidate[] = probed
    ? probed.candidates
    : group.items.map((x) => ({
        path: `m:${x.id}`,
        name: x.title,
        suggested_name: x.suggested_name,
        description: x.description,
        conflict: x.installed || undefined,
      }));

  const installMut = useMutation({
    mutationFn: async () => {
      const targetTenant = tenant;
      const picked = candidates.filter(
        (c) => selected.has(c.path) && results[c.path]?.status !== "created",
      );
      if (probed) {
        const res = await batchImportSkills({
          tenant: targetTenant,
          kind: "git",
          body: {
            scope: projectId ? "project" : "tenant",
            project_id: projectId,
            mode,
            applicable_agents: agents,
            source: {
              url: probed.url,
              ref: probed.ref,
              commit: probed.commit,
            },
            items: picked.map((c) => ({
              path: c.path,
              name: (customNames[c.path] ?? c.suggested_name).trim(),
              description: c.description || undefined,
            })),
          },
        });
        return res.items;
      }
      return installMarketplaceSkills({
        picked,
        customNames,
        projectId,
        mode,
        agents,
        targetTenant,
      });
    },
    onSuccess: (items) => {
      void qc.invalidateQueries({ queryKey: capKeys.kind(tenant, "skill") });
      void qc.invalidateQueries({ queryKey: capKeys.assignmentLists(tenant) });
      void qc.invalidateQueries({ queryKey: capKeys.marketplace(tenant) });
      const batchResults: Record<string, ImportItemResult> = {};
      for (const it of items) {
        batchResults[it.path] = it;
      }
      setResults((prev) => ({ ...prev, ...batchResults }));
      const created = items.filter((i) => i.status === "created");
      const failed = items.filter((i) => i.status !== "created");
      if (created.length > 0) {
        const createdKeys = new Set(created.map((c) => c.path));
        setSelected((prev) => {
          const next = new Set(prev);
          for (const k of createdKeys) next.delete(k);
          return next;
        });
        toast.add({
          type: failed.length > 0 ? "info" : "success",
          title: t("capabilities:skill.import.doneSummary", {
            created: created.length,
            total: items.length,
          }),
        });
      }
      if (failed.length === 0 && created.length > 0) {
        onClose();
        onInstalled?.();
      }
    },
  });

  const selectionValidation = validateSelection(candidates, selected, customNames);

  return (
    <Dialog open onOpenChange={(o) => !o && !installMut.isPending && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <FolderGit2Icon className="size-4 text-muted-foreground" />
            <span>{group.repo}</span>
          </DialogTitle>
        </DialogHeader>
        <div className="flex max-h-[68vh] flex-col gap-4 overflow-y-auto pr-1">
          {installMut.isError ? <ErrorAlert error={installMut.error} /> : null}
          {probing ? (
            <div className="flex items-center gap-2 text-xs text-muted-foreground">
              <Spinner />
              <span>{t("capabilities:discover.probingRepo")}</span>
            </div>
          ) : probeError ? (
            <Alert>
              <InfoIcon />
              <AlertDescription>
                {t("capabilities:discover.repoFallbackNotice", { error: probeError })}
              </AlertDescription>
            </Alert>
          ) : null}

          <SkillCandidateList
            idPrefix={id}
            candidates={candidates}
            selectedPaths={selected}
            customNames={customNames}
            duplicateNames={selectionValidation.duplicates}
            results={results}
            disabled={installMut.isPending}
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
                  candidates
                    .filter((c) => !c.conflict && results[c.path]?.status !== "created")
                    .map((c) => c.path),
                ),
              )
            }
            onClearAll={() => setSelected(new Set())}
            onNameChange={(path, val) => setCustomNames((prev) => ({ ...prev, [path]: val }))}
          />

          <AgentPicker
            tenant={tenant}
            capability="skill"
            idPrefix={`${id}-agent`}
            value={agents}
            onChange={setAgents}
          />
          <Field>
            <FieldLabel>{t("capabilities:fields.mode")}</FieldLabel>
            <OptionSelect
              label={t("capabilities:fields.mode")}
              value={mode}
              disabled={installMut.isPending}
              options={[
                { value: "default", label: t("capabilities:modes.default") },
                { value: "optional", label: t("capabilities:modes.optional") },
              ]}
              onChange={(v) => setMode(v as "default" | "optional")}
            />
          </Field>
        </div>
        <DialogFooter>
          <Button type="button" variant="outline" disabled={installMut.isPending} onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            type="button"
            disabled={probing || !selectionValidation.valid || installMut.isPending}
            onClick={() => installMut.mutate()}
          >
            {installMut.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("capabilities:skill.import.installCount", { count: selected.size })}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
