import { describe, expect, it } from "vite-plus/test";

import { navLeaves, TENANT_NAV } from "~/features/shell/nav";
import { readRawSources } from "~/test/rawSources";

const OPEN: Record<string, string> = {
  "_app/t/$tenantSlug/instances.tsx":
    "布局：实例列表（index）自行检查；实例详情项目管理员也能从项目详情打开，可见性由后端判定",
  "_app/t/$tenantSlug/instances/$instanceId.tsx": "同上",
  "_app/t/$tenantSlug/operations/$operationId.tsx":
    "202 操作的进度页，发起操作的成员都能打开，可见性由后端判定",
};

const routes = readRawSources(import.meta.url, {
  dir: "../../routes/_app",
  extensions: [".tsx"],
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

  it("uses the same permission for every nested leaf menu item and its page", () => {
    const leaves = navLeaves(TENANT_NAV);
    expect(leaves).toHaveLength(24);
    expect(leaves.filter((item) => !item.action)).toEqual([]);

    const mismatched: string[] = [];
    for (const item of leaves) {
      if (!item.action) continue;
      const rel = item.to.replace(/^\/t\/\$tenantSlug\/?/, "");
      if (!rel) {
        if (!GUARD.test(files["_app/t/$tenantSlug/index.tsx"] ?? "")) {
          mismatched.push(`${item.to}: missing index guard`);
        }
        continue;
      }
      const parts = rel.split("/");
      const chain = [
        `_app/t/$tenantSlug/${rel}.tsx`,
        `_app/t/$tenantSlug/${rel}/index.tsx`,
        ...parts.map((_, i) => `_app/t/$tenantSlug/${parts.slice(0, i + 1).join("/")}.tsx`),
      ];
      const actions = new Set(
        chain.flatMap((f) =>
          [...(files[f] ?? "").matchAll(/requireCan\("([^"]+)"\)/g)].map((m) => m[1]!),
        ),
      );
      if (actions.size === 0 || !actions.has(item.action)) {
        mismatched.push(`${item.to}: ${item.action}`);
      }
    }
    expect(mismatched).toEqual([]);
  });

  it("guards the platform area as a whole", () => {
    expect(files["_app/platform.tsx"]).toMatch(/beforeLoad/);
  });
});
