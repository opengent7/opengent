import { describe, expect, it } from "vite-plus/test";

// 菜单按角色显隐（AGENTS.md §4.5），直接打开地址时由路由的 beforeLoad 拦截：租户区的页面自身或上层布局要有
// requireCan(...)，或在 beforeLoad 中按 context.access 判断（例如按项目判断的 can(...)）；租户布局（$tenantSlug.tsx）的 beforeLoad 只解析租户与成员关系，不算权限检查。平台区由 platform.tsx
// 统一检查超级管理员。前端只负责体验，鉴权在后端。
const OPEN: Record<string, string> = {
  "_app/t/$tenantSlug/instances.tsx":
    "布局：实例列表（index）自行检查；实例详情项目管理员也能从项目详情打开，可见性由后端判定",
  "_app/t/$tenantSlug/instances/$instanceId.tsx": "同上",
  "_app/t/$tenantSlug/operations/$operationId.tsx":
    "202 操作的进度页，发起操作的成员都能打开，可见性由后端判定",
};

const routes = import.meta.glob<string>("../../routes/_app/**/*.tsx", {
  query: "?raw",
  import: "default",
  eager: true,
});
const files = Object.fromEntries(
  Object.entries(routes).map(([k, v]) => [k.slice("../../routes/".length), v]),
);

const GUARD = /requireCan\(|beforeLoad[\s\S]*context\.access/;

function guarded(file: string): boolean {
  if (GUARD.test(files[file] ?? "")) return true;
  const parts = file.replace(/\.tsx$/, "").split("/");
  for (let i = parts.length - 1; i > 3; i--) {
    if (GUARD.test(files[`${parts.slice(0, i).join("/")}.tsx`] ?? "")) return true;
  }
  return false;
}

describe("route guards", () => {
  it("guards every tenant page with requireCan", () => {
    const tenantPages = Object.keys(files).filter(
      (f) => f.startsWith("_app/t/$tenantSlug/") && /createFileRoute/.test(files[f]!),
    );
    expect(tenantPages.length).toBeGreaterThan(20);
    expect(tenantPages.filter((f) => !guarded(f) && !OPEN[f])).toEqual([]);
    expect(Object.keys(OPEN).filter((f) => guarded(f) || !files[f])).toEqual([]);
  });

  it("guards the platform area as a whole", () => {
    expect(files["_app/platform.tsx"]).toMatch(/beforeLoad/);
  });
});
