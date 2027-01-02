import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ChevronDownIcon } from "~/components/icons";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "~/components/ui/select";
import type { CapabilityKind } from "~/features/capabilities/api";
import { modeKeys } from "~/features/capabilities/api";
import { instanceCapabilityFilter } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";

export type Mode = "default" | "optional" | "disabled" | "inherit";

export type ModeMutationVars = {
  kind: CapabilityKind;
  id: string;
  mode: Mode;
};

export function useCapabilityModeMutation(
  tenant: string,
  kind: CapabilityKind,
  projectId?: string,
) {
  const { t } = useTranslation("capabilities");
  return useApiMutation({
    mutationFn: ({ kind: itemKind, id, mode }: ModeMutationVars) =>
      api.capabilities.setAssignment({
        headers: { "X-OpenGent-Tenant": tenant },
        body: { capability_type: itemKind, capability_id: id, mode, project_id: projectId },
      }),
    invalidateFilters: () => [instanceCapabilityFilter(tenant)],
    invalidate: modeKeys(tenant, kind, projectId),
    success: t("modeSaved"),
  });
}

type ModeSelectProps = {
  tenant: string;
  kind: CapabilityKind;
  id: string;
  name: string;
  value: Mode;
  options: readonly Mode[];
  projectId?: string;
  onSelectMode?: (vars: ModeMutationVars) => void;
  pending?: boolean;
};

type MountedModeSelectProps = {
  label: string;
  value: Mode;
  options: readonly Mode[];
  disabled: boolean;
  onChange: (mode: Mode) => void;
};

function MountedModeSelect({ label, value, options, disabled, onChange }: MountedModeSelectProps) {
  const { t } = useTranslation("capabilities");
  const items = options.map((m) => ({ value: m, label: t(`modes.${m}`) }));
  return (
    <Select<string>
      defaultOpen
      value={value}
      items={items}
      disabled={disabled}
      onValueChange={(next) => {
        if (next !== null && next !== value) {
          onChange(next as Mode);
        }
      }}
    >
      <SelectTrigger aria-label={label} className="w-36">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectGroup>
          {items.map((o) => (
            <SelectItem key={o.value} value={o.value}>
              {o.label}
            </SelectItem>
          ))}
        </SelectGroup>
      </SelectContent>
    </Select>
  );
}

function StandaloneMountedModeSelect({
  tenant,
  kind,
  id,
  label,
  value,
  options,
  projectId,
}: {
  tenant: string;
  kind: CapabilityKind;
  id: string;
  label: string;
  value: Mode;
  options: readonly Mode[];
  projectId?: string;
}) {
  const mutation = useCapabilityModeMutation(tenant, kind, projectId);
  return (
    <MountedModeSelect
      label={label}
      value={value}
      options={options}
      disabled={mutation.isPending}
      onChange={(mode) => mutation.mutate({ kind, id, mode })}
    />
  );
}

export function ModeSelect({
  tenant,
  kind,
  id,
  name,
  value,
  options,
  projectId,
  onSelectMode,
  pending = false,
}: ModeSelectProps) {
  const { t } = useTranslation("capabilities");
  const [mounted, setMounted] = useState(false);
  const label = t("modeFor", { name });

  if (!mounted) {
    return (
      <button
        type="button"
        role="combobox"
        aria-label={label}
        aria-controls={undefined}
        aria-expanded={false}
        aria-haspopup="listbox"
        disabled={pending}
        className="flex h-8 w-36 cursor-pointer items-center justify-between gap-1.5 rounded-md border border-input bg-background px-3 py-1.5 text-sm whitespace-nowrap transition-colors duration-150 outline-none hover:border-foreground/25 focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring/40 disabled:cursor-not-allowed disabled:bg-muted/50 disabled:opacity-60 dark:bg-input/20 dark:hover:bg-input/40 [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4"
        onClick={() => setMounted(true)}
        onKeyDown={(e) => {
          if (e.key === "ArrowDown" || e.key === "ArrowUp" || e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            setMounted(true);
          }
        }}
      >
        <span className="flex flex-1 items-center gap-1.5 truncate text-left">
          {t(`modes.${value}`)}
        </span>
        <ChevronDownIcon className="pointer-events-none size-4 text-muted-foreground" />
      </button>
    );
  }

  if (onSelectMode) {
    return (
      <MountedModeSelect
        label={label}
        value={value}
        options={options}
        disabled={pending}
        onChange={(mode) => onSelectMode({ kind, id, mode })}
      />
    );
  }

  return (
    <StandaloneMountedModeSelect
      tenant={tenant}
      kind={kind}
      id={id}
      label={label}
      value={value}
      options={options}
      projectId={projectId}
    />
  );
}
