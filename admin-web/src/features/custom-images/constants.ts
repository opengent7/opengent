import type { components } from "@opengent/sdk";

type CustomImage = components["schemas"]["CustomImage"];
type Vulnerability = components["schemas"]["CustomImageVulnerability"];

export const IMAGE_SCOPES = [
  "tenant",
  "project",
] as const satisfies readonly CustomImage["scope"][];

export const IMAGE_STATUSES = [
  "active",
  "deprecated",
] as const satisfies readonly CustomImage["status"][];

export const SEVERITIES = [
  "CRITICAL",
  "HIGH",
  "MEDIUM",
  "LOW",
  "UNKNOWN",
] as const satisfies readonly Vulnerability["severity"][];
export type Severity = (typeof SEVERITIES)[number];

export const FINDING_SORTS = ["severity", "package", "id"] as const;
export type FindingSort = (typeof FINDING_SORTS)[number];

export const SELECTABLE_RUNTIME_PROVIDERS = [
  "claude-code",
  "codex",
  "opencode",
  "pi",
  "antigravity",
] as const;

export type SelectableRuntimeProvider = (typeof SELECTABLE_RUNTIME_PROVIDERS)[number];

export type ProvidersMode = "default" | "custom";

export type SpecFormValues = {
  baseVersion: 1 | 2;
  providersMode: ProvidersMode;
  providers: SelectableRuntimeProvider[];
  apt: string;
  npm: string;
  pip: string;
  pathPrepend: string;
  env: { name: string; value: string }[];
  files: { path: string; mode: string; content: string }[];
  run: { command: string }[];
};

export const EMPTY_SPEC_FORM: SpecFormValues = {
  baseVersion: 1,
  providersMode: "default",
  providers: [],
  apt: "",
  npm: "",
  pip: "",
  pathPrepend: "",
  env: [],
  files: [],
  run: [],
};
