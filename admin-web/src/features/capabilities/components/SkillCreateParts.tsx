import type { components } from "@opengent/sdk";
import { CheckCircle2Icon, TriangleAlertIcon, XCircleIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import type { ProbeSkillCandidate } from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import { CAPABILITY_NAME_RE } from "~/features/capabilities/limits";

type ImportItemResult = components["schemas"]["ImportSkillItemResult"];

export function DeliveryFields({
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

export function validateSelection(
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

export function SkillCandidateList({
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

  const nonConflict = candidates.filter(
    (c) => !c.conflict && results[c.path]?.status !== "created",
  );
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
                    <span className="truncate font-mono text-xs text-muted-foreground">
                      {c.path}
                    </span>
                  ) : null}
                  {c.conflict && !isCreated ? (
                    <Badge variant="outline" className="text-xs">
                      {t("capabilities:skill.import.conflictBadge")}
                    </Badge>
                  ) : null}
                  {c.frontmatter_error ? (
                    <Badge variant="outline" className="text-xs">
                      {t("capabilities:skill.import.frontmatterWarning")}
                    </Badge>
                  ) : null}
                  {result?.status === "created" ? (
                    <Badge variant="secondary" className="gap-1 text-xs">
                      <CheckCircle2Icon className="size-3" />
                      {t("capabilities:skill.import.statusCreated")}
                    </Badge>
                  ) : result ? (
                    <Badge variant="destructive" className="gap-1 text-xs">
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
