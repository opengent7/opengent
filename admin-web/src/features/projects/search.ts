// 放纯常量模块：路由 validateSearch 在入口包内，若从页面模块导入会把整页打进首屏。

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
  return LEGACY_TAB_MAP[raw] ?? "overview";
}
