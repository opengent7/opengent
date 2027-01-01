export type T3ManagedSettingKind = "boolean" | "enum" | "string" | "json";

export type T3ManagedSettingSpec = {
  key: string;
  kind: T3ManagedSettingKind;
  defaultValue: unknown;
  options?: readonly string[];
  nullable?: boolean;
  maxLength?: number;
};

const RUNTIME_MODE_ORDER = [
  "approval-required",
  "auto-accept-edits",
  "auto",
  "full-access",
] as const;

export const T3_MANAGED_SETTING_SPECS: readonly T3ManagedSettingSpec[] = [
  {
    key: "defaultRuntimeMode",
    kind: "enum",
    defaultValue: "auto",
    options: RUNTIME_MODE_ORDER,
  },
  {
    key: "defaultThreadEnvMode",
    kind: "enum",
    defaultValue: "local",
    options: ["local", "worktree"],
  },
  {
    key: "pullRequestMergeMethod",
    kind: "enum",
    defaultValue: null,
    nullable: true,
    options: ["merge", "squash", "rebase", "fast-forward"],
  },
  {
    key: "worktreeSubmodules",
    kind: "enum",
    defaultValue: null,
    nullable: true,
    options: ["recursive", "top-level", "none"],
  },
  {
    key: "branchNamingMode",
    kind: "enum",
    defaultValue: "semantic",
    options: ["static", "semantic", "custom"],
  },
  {
    key: "branchNamePrefix",
    kind: "string",
    defaultValue: "",
    maxLength: 128,
  },
  {
    key: "responseStreamingMode",
    kind: "enum",
    defaultValue: "turn",
    options: ["turn", "paragraph"],
  },
  {
    key: "removeAgentCreditsOnMerge",
    kind: "boolean",
    defaultValue: false,
  },
  {
    key: "newWorktreesStartFromOrigin",
    kind: "boolean",
    defaultValue: false,
  },
  {
    key: "promptSuggestionsEnabled",
    kind: "boolean",
    defaultValue: true,
  },
  {
    key: "reviewGuidesEnabled",
    kind: "boolean",
    defaultValue: true,
  },
  {
    key: "workflowsEnabled",
    kind: "boolean",
    defaultValue: true,
  },
  {
    key: "threadGroupsEnabled",
    kind: "boolean",
    defaultValue: true,
  },
];

const SPEC_BY_KEY = new Map(T3_MANAGED_SETTING_SPECS.map((s) => [s.key, s]));

export function getT3ManagedSettingSpec(key: string): T3ManagedSettingSpec | undefined {
  return SPEC_BY_KEY.get(key);
}

export function allowedRuntimeModesForCeiling(maxRuntimeMode?: string): readonly string[] {
  if (!maxRuntimeMode) return RUNTIME_MODE_ORDER;
  const ceilingIdx = RUNTIME_MODE_ORDER.indexOf(
    maxRuntimeMode as (typeof RUNTIME_MODE_ORDER)[number],
  );
  if (ceilingIdx < 0) return RUNTIME_MODE_ORDER;
  return RUNTIME_MODE_ORDER.slice(0, ceilingIdx + 1);
}

export function defaultT3ManagedSettingValue(key: string, maxRuntimeMode?: string): unknown {
  const spec = SPEC_BY_KEY.get(key);
  if (!spec) return true;
  if (key === "defaultRuntimeMode") {
    const allowed = allowedRuntimeModesForCeiling(maxRuntimeMode);
    if (allowed.includes("auto")) return "auto";
    return allowed[allowed.length - 1] ?? "approval-required";
  }
  return spec.defaultValue;
}

export function defaultT3ManagedSettingText(key: string, maxRuntimeMode?: string): string {
  return JSON.stringify(defaultT3ManagedSettingValue(key, maxRuntimeMode));
}

function hasControlChar(s: string): boolean {
  for (let i = 0; i < s.length; i++) {
    const code = s.charCodeAt(i);
    if (code <= 0x1f || code === 0x7f) return true;
  }
  return false;
}

export function parseT3ManagedSettingDraft(
  key: string,
  valueText: string,
  maxRuntimeMode?: string,
): { ok: true; value: unknown } | { ok: false; reason: "json" | "value" | "ceiling" } {
  let parsed: unknown;
  try {
    parsed = JSON.parse(valueText);
  } catch {
    return { ok: false, reason: "json" };
  }
  const spec = SPEC_BY_KEY.get(key);
  if (!spec) return { ok: true, value: parsed };

  switch (spec.kind) {
    case "boolean":
      return typeof parsed === "boolean"
        ? { ok: true, value: parsed }
        : { ok: false, reason: "value" };
    case "string": {
      if (typeof parsed !== "string") return { ok: false, reason: "value" };
      if (hasControlChar(parsed)) return { ok: false, reason: "value" };
      const trimmed = parsed.trim();
      if (spec.maxLength !== undefined && Array.from(trimmed).length > spec.maxLength) {
        return { ok: false, reason: "value" };
      }
      return { ok: true, value: trimmed };
    }
    case "enum": {
      if (parsed === null) {
        return spec.nullable ? { ok: true, value: null } : { ok: false, reason: "value" };
      }
      if (typeof parsed !== "string" || !spec.options?.includes(parsed)) {
        return { ok: false, reason: "value" };
      }
      if (key === "defaultRuntimeMode" && maxRuntimeMode) {
        const allowed = allowedRuntimeModesForCeiling(maxRuntimeMode);
        if (!allowed.includes(parsed)) return { ok: false, reason: "ceiling" };
      }
      return { ok: true, value: parsed };
    }
    default:
      return { ok: true, value: parsed };
  }
}
