export const PROJECT_TABS = [
  "overview",
  "members",
  "compute",
  "quota",
  "capabilities",
  "environment",
] as const;
export type ProjectTab = (typeof PROJECT_TABS)[number];

const LEGACY_TAB_MAP: Record<string, ProjectTab> = {
  machines: "compute",
  instances: "compute",
  secrets: "capabilities",
  egress: "environment",
  lifecycle: "environment",
  images: "environment",
};

export function normalizeProjectTab(raw: unknown): ProjectTab {
  if (typeof raw !== "string") return "overview";
  if ((PROJECT_TABS as readonly string[]).includes(raw)) return raw as ProjectTab;
  return Object.prototype.hasOwnProperty.call(LEGACY_TAB_MAP, raw)
    ? LEGACY_TAB_MAP[raw]!
    : "overview";
}
