import { EMPTY_SPEC_FORM, type SpecFormValues } from "~/features/custom-images/constants";

export type TemplatePresetId =
  | "standard"
  | "python-uv"
  | "node-pnpm"
  | "go-tools"
  | "claude-focused"
  | "codex-focused"
  | "cli-media"
  | "minimal-base";

export type StarterPresetId = Exclude<TemplatePresetId, "standard">;
export type BuilderPresetSelection = "blank" | StarterPresetId;

export type TemplatePreset = {
  id: TemplatePresetId;
  kind: "runtime" | "starter";
  categoryKey: "default" | "codingAgent" | "language" | "tools" | "minimal";
  defaultKey: string;
  spec: SpecFormValues;
  highlights: readonly string[];
};

export const TEMPLATE_PRESETS: readonly TemplatePreset[] = [
  {
    id: "standard",
    kind: "runtime",
    categoryKey: "default",
    defaultKey: "standard-custom",
    spec: { ...EMPTY_SPEC_FORM },
    highlights: ["Claude Code", "Codex", "OpenCode", "Pi", "Antigravity"],
  },
  {
    id: "python-uv",
    kind: "starter",
    categoryKey: "language",
    defaultKey: "python-uv",
    spec: {
      ...EMPTY_SPEC_FORM,
      apt: "python3-venv",
      pip: "uv\nhttpx\npytest",
    },
    highlights: ["python3-venv", "uv", "httpx", "pytest"],
  },
  {
    id: "node-pnpm",
    kind: "starter",
    categoryKey: "language",
    defaultKey: "node-pnpm",
    spec: {
      ...EMPTY_SPEC_FORM,
      npm: "pnpm@9.15.0\ntsx@4.19.2\ntypescript@5.8.3",
    },
    highlights: ["pnpm", "tsx", "typescript"],
  },
  {
    id: "go-tools",
    kind: "starter",
    categoryKey: "language",
    defaultKey: "go-tools",
    spec: {
      ...EMPTY_SPEC_FORM,
      apt: "golang-go\nmake\njq\nripgrep",
    },
    highlights: ["golang-go", "make", "jq", "ripgrep"],
  },
  {
    id: "claude-focused",
    kind: "starter",
    categoryKey: "codingAgent",
    defaultKey: "claude-code-lean",
    spec: {
      ...EMPTY_SPEC_FORM,
      baseVersion: 2,
      providersMode: "custom",
      providers: ["claude-code"],
    },
    highlights: ["Claude Code"],
  },
  {
    id: "codex-focused",
    kind: "starter",
    categoryKey: "codingAgent",
    defaultKey: "codex-lean",
    spec: {
      ...EMPTY_SPEC_FORM,
      baseVersion: 2,
      providersMode: "custom",
      providers: ["codex"],
    },
    highlights: ["Codex"],
  },
  {
    id: "cli-media",
    kind: "starter",
    categoryKey: "tools",
    defaultKey: "cli-media-tools",
    spec: {
      ...EMPTY_SPEC_FORM,
      apt: "jq\nripgrep\nffmpeg\nsqlite3",
    },
    highlights: ["jq", "ripgrep", "ffmpeg", "sqlite3"],
  },
  {
    id: "minimal-base",
    kind: "starter",
    categoryKey: "minimal",
    defaultKey: "minimal-base",
    spec: {
      ...EMPTY_SPEC_FORM,
      baseVersion: 2,
      providersMode: "custom",
      providers: [],
    },
    highlights: [],
  },
];

export const STARTER_TEMPLATE_PRESETS: readonly TemplatePreset[] = TEMPLATE_PRESETS.filter(
  (p) => p.kind === "starter",
);

export function findTemplatePreset(id: string | undefined): TemplatePreset | undefined {
  if (!id) return undefined;
  return TEMPLATE_PRESETS.find((p) => p.id === id);
}

export function resolveStarterPresetId(id: string | undefined): BuilderPresetSelection {
  const found = findTemplatePreset(id);
  if (!found || found.kind !== "starter") return "blank";
  return found.id as StarterPresetId;
}

export function cloneSpecValues(spec: SpecFormValues): SpecFormValues {
  return {
    ...spec,
    providers: [...spec.providers],
    env: spec.env.map((e) => ({ ...e })),
    files: spec.files.map((f) => ({ ...f })),
    run: spec.run.map((r) => ({ ...r })),
  };
}

export function clonePresetSpec(preset: TemplatePreset): SpecFormValues {
  return cloneSpecValues(preset.spec);
}

function normalizedLines(text: string): string[] {
  return text
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
}

function canonicalSpecForm(v: SpecFormValues) {
  const providers = v.providersMode === "custom" ? [...new Set(v.providers)].sort() : [];
  const env = v.env
    .map((row) => ({ name: row.name.trim(), value: row.value }))
    .filter((row) => row.name.length > 0 || row.value.trim().length > 0);
  const files = v.files
    .map((row) => ({
      path: row.path.trim(),
      mode: row.mode.trim(),
      content: row.content,
    }))
    .filter((row) => row.path.length > 0 || row.content.trim().length > 0);
  const run = v.run.map((row) => row.command.trim()).filter((cmd) => cmd.length > 0);
  return {
    baseVersion: v.baseVersion,
    providersMode: v.providersMode,
    providers,
    apt: normalizedLines(v.apt),
    npm: normalizedLines(v.npm),
    pip: normalizedLines(v.pip),
    pathPrepend: normalizedLines(v.pathPrepend),
    env,
    files,
    run,
  };
}

export function specFormEquals(a: SpecFormValues, b: SpecFormValues): boolean {
  return JSON.stringify(canonicalSpecForm(a)) === JSON.stringify(canonicalSpecForm(b));
}

const CLONE_KEY_MAX_LEN = 63;

function buildCloneKey(stem: string, suffix: string): string {
  const maxStem = CLONE_KEY_MAX_LEN - suffix.length;
  const trimmed = stem.slice(0, maxStem).replace(/-+$/g, "");
  return trimmed ? `${trimmed}${suffix}` : `template${suffix}`.slice(0, CLONE_KEY_MAX_LEN);
}

export function suggestCloneKey(sourceKey: string): string {
  const rawLower = sourceKey.trim().toLowerCase();
  const normalized = rawLower
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/-+/g, "-")
    .replace(/^-+|-+$/g, "");
  if (!normalized) return "template-copy";

  const copyMatch = /^(.*?)-copy(?:-(\d+))?$/.exec(normalized);
  let candidate: string;
  if (copyMatch && copyMatch[1]) {
    const stem = copyMatch[1];
    const currentNum = copyMatch[2] ? Number(copyMatch[2]) : 1;
    const nextNum =
      Number.isSafeInteger(currentNum) && currentNum >= 1 && currentNum < 999_999
        ? currentNum + 1
        : 2;
    candidate = buildCloneKey(stem, `-copy-${nextNum}`);
  } else {
    candidate = buildCloneKey(normalized, "-copy");
  }

  if (candidate === rawLower) {
    candidate = buildCloneKey(normalized, "-copy-2");
    if (candidate === rawLower) {
      candidate = buildCloneKey(normalized, "-copy-3");
    }
  }
  return candidate;
}

export function clampTemplateName(name: string): string {
  const trimmed = name.trim();
  let out = "";
  for (const cp of trimmed) {
    if (out.length + cp.length > 100) break;
    out += cp;
  }
  return out.trimEnd();
}
