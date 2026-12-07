// 放纯常量模块：路由 validateSearch 在入口包内，若从页面模块导入会把整页打进首屏。

export const PROJECT_TABS = [
  "overview",
  "members",
  "machines",
  "instances",
  "quota",
  "lifecycle",
  "secrets",
  "egress",
  "capabilities",
  "images",
] as const;
export type ProjectTab = (typeof PROJECT_TABS)[number];
