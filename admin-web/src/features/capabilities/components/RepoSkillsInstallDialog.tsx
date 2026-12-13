import { useMutation, useQueryClient } from "@tanstack/react-query";
import { FolderGit2Icon, InfoIcon, TriangleAlertIcon } from "lucide-react";
import { useEffect, useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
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
import { Field, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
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
import { CAPABILITY_NAME_RE } from "~/features/capabilities/limits";
import { OptionSelect } from "~/features/config/components/OptionSelect";

export type SkillRepoGroup = {
  kind: "repo";
  repo: string;
  items: MarketplaceItem[];
  totalInstalls: number;
};

/**
 * RepoSkillsInstallDialog mirrors Magpie's `repoSheet`: probes the full GitHub repository
 * via `probeSkillSource` to list every SKILL.md candidate, falling back to the catalog's listed skills
 * if probing fails, and installs picked skills in one batch.
 */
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
  const [filter, setFilter] = useState("");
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
  const [failedItems, setFailedItems] = useState<{ name: string; error?: string }[]>([]);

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
          // Carry over pre-selected marketplace items onto probed paths.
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

  const rows = probed
    ? probed.candidates.map((c) => ({
        key: c.path,
        path: c.path,
        title: c.name,
        suggestedName: c.suggested_name,
        description: c.description,
        installed: Boolean(c.conflict),
        frontmatterError: c.frontmatter_error,
      }))
    : group.items.map((x) => ({
        key: `m:${x.id}`,
        path: x.skill_id ?? x.suggested_name,
        title: x.title,
        suggestedName: x.suggested_name,
        description: x.description,
        installed: x.installed,
        frontmatterError: undefined as string | undefined,
      }));

  const filterTerm = filter.trim().toLowerCase();
  const filteredRows = filterTerm
    ? rows.filter((r) =>
        `${r.title} ${r.suggestedName} ${r.description}`.toLowerCase().includes(filterTerm),
      )
    : rows;

  const freshRows = rows.filter((r) => !r.installed);
  const allFreshSelected = freshRows.length > 0 && freshRows.every((r) => selected.has(r.key));

  const installMut = useMutation({
    mutationFn: async () => {
      const targetTenant = tenant;
      const picked = rows.filter((r) => selected.has(r.key));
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
            items: picked.map((r) => ({
              path: r.path,
              name: (customNames[r.key] ?? r.suggestedName).trim(),
              description: r.description || undefined,
            })),
          },
        });
        return res.items.map((it) => ({
          key: it.path,
          name: it.name,
          status: it.status,
          error: it.error,
        }));
      }
      // Fallback: install listed marketplace items sequentially with pinned tenant header.
      const headers = { "X-OpenGent-Tenant": targetTenant };
      const out: {
        key: string;
        name: string;
        status: "created" | "exists" | "failed";
        error?: string;
      }[] = [];
      for (const r of picked) {
        const itemId = r.key.slice(2);
        const targetName = (customNames[r.key] ?? r.suggestedName).trim();
        try {
          await api.capabilities.installMarketplaceItem({
            body: {
              id: itemId,
              scope: projectId ? "project" : "tenant",
              project_id: projectId,
              name: targetName,
              mode,
              applicable_agents: agents,
            },
            headers,
          });
          out.push({ key: r.key, name: targetName, status: "created" });
        } catch (e) {
          out.push({
            key: r.key,
            name: targetName,
            status: "failed",
            error: e instanceof Error ? e.message : String(e),
          });
        }
      }
      return out;
    },
    onSuccess: (items) => {
      void qc.invalidateQueries({ queryKey: capKeys.all(tenant) });
      const created = items.filter((i) => i.status === "created");
      const failed = items.filter((i) => i.status !== "created");
      setFailedItems(failed.map((f) => ({ name: f.name, error: f.error })));
      if (created.length > 0) {
        const createdKeys = new Set(created.map((c) => c.key));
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
      if (failed.length === 0) {
        onClose();
        onInstalled?.();
      }
    },
  });

  const pickedValid =
    selected.size > 0 &&
    rows
      .filter((r) => selected.has(r.key))
      .every((r) => CAPABILITY_NAME_RE.test((customNames[r.key] ?? r.suggestedName).trim()));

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
          {failedItems.length > 0 ? (
            <Alert variant="destructive">
              <TriangleAlertIcon />
              <AlertDescription>
                {failedItems
                  .map(
                    (f) => `${f.name}: ${f.error || t("capabilities:skill.import.statusFailed")}`,
                  )
                  .join("; ")}
              </AlertDescription>
            </Alert>
          ) : null}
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

          <div className="flex items-center justify-between gap-2">
            <span className="text-xs text-muted-foreground">
              {t("capabilities:discover.repoSkillCount", { count: rows.length })}
            </span>
            {freshRows.length > 1 ? (
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() =>
                  setSelected(allFreshSelected ? new Set() : new Set(freshRows.map((r) => r.key)))
                }
              >
                {allFreshSelected
                  ? t("capabilities:skill.import.selectNone")
                  : t("capabilities:skill.import.selectAll")}
              </Button>
            ) : null}
          </div>

          {rows.length > 8 ? (
            <Input
              placeholder={t("capabilities:skill.import.filterPlaceholder")}
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            />
          ) : null}

          <div className="flex max-h-64 flex-col divide-y overflow-y-auto rounded-lg border">
            {filteredRows.map((r) => {
              const checked = selected.has(r.key);
              const targetName = customNames[r.key] ?? r.suggestedName;
              const nameInvalid = checked && !CAPABILITY_NAME_RE.test(targetName.trim());
              return (
                <div key={r.key} className="flex items-start gap-3 p-3">
                  <Checkbox
                    id={`${id}-${r.key}`}
                    checked={checked}
                    disabled={r.installed || installMut.isPending}
                    onCheckedChange={(on) =>
                      setSelected((prev) => {
                        const next = new Set(prev);
                        if (on) next.add(r.key);
                        else next.delete(r.key);
                        return next;
                      })
                    }
                  />
                  <div className="flex min-w-0 flex-1 flex-col gap-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <label
                        htmlFor={`${id}-${r.key}`}
                        className="cursor-pointer text-sm font-medium"
                      >
                        {r.title}
                      </label>
                      {r.installed ? (
                        <Badge variant="secondary" className="text-[10px]">
                          {t("capabilities:marketplace.installed")}
                        </Badge>
                      ) : null}
                      {r.frontmatterError ? (
                        <Badge variant="outline" className="text-[10px]">
                          {t("capabilities:skill.import.frontmatterWarning")}
                        </Badge>
                      ) : null}
                    </div>
                    {r.description ? (
                      <p className="line-clamp-2 text-xs text-muted-foreground">{r.description}</p>
                    ) : null}
                    {checked ? (
                      <Input
                        aria-label={t("capabilities:fields.name")}
                        className="mt-1 h-7 max-w-64 font-mono text-xs"
                        aria-invalid={nameInvalid}
                        value={targetName}
                        onChange={(e) =>
                          setCustomNames((prev) => ({ ...prev, [r.key]: e.target.value }))
                        }
                      />
                    ) : null}
                  </div>
                </div>
              );
            })}
          </div>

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
            disabled={probing || !pickedValid || installMut.isPending}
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
