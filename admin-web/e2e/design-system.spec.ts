import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

const WCAG_AA = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];
const COLOR_THEMES = ["zinc", "slate", "blue", "violet", "green", "orange"] as const;
const ALLOWED_FONT_SIZES = new Set(["13px", "14px", "20px"]);
const INITIALS_AVATAR = "[data-slot=avatar-fallback]";

test.describe("design system invariants", () => {
  test("enforces single sans font, three font sizes, no bold, and no dots/arrows in rendered DOM", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    for (const path of ["./t/acme", "./t/acme/instances", "./t/acme/settings"]) {
      await page.goto(path);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expect(page.locator("[data-slot=skeleton]")).toHaveCount(0);

      const audit = await page.evaluate(() => {
        const fontFamilies = new Set<string>();
        const sizes = new Set<string>();
        const boldNodes: string[] = [];
        const serifNodes: string[] = [];

        const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
        let node = walker.nextNode();
        while (node) {
          const text = node.textContent?.trim();
          const el = node.parentElement;
          if (text && el && !el.closest("svg")) {
            const style = getComputedStyle(el);
            if (style.display !== "none" && style.visibility !== "hidden" && el.offsetHeight > 0) {
              fontFamilies.add(style.fontFamily);
              sizes.add(style.fontSize);
              const weight = Number.parseInt(style.fontWeight, 10);
              if (Number.isFinite(weight) && weight >= 600) {
                boldNodes.push(`${el.tagName}:${style.fontWeight}:${text.slice(0, 20)}`);
              }
              if (/\bserif\b/i.test(style.fontFamily.replace(/sans-serif/gi, ""))) {
                serifNodes.push(`${el.tagName}:${style.fontFamily}`);
              }
            }
          }
          node = walker.nextNode();
        }
        const bodyText = document.body.innerText;
        const forbiddenGlyphs = bodyText.match(/[·•・→←↑↓↗↘↖↙⟶➜›»]/g) ?? [];
        const visibleGroupLabels = document.querySelectorAll(
          "[data-sidebar=sidebar] [data-sidebar=group-label]",
        ).length;
        return {
          fontFamilies: [...fontFamilies],
          sizes: [...sizes],
          boldNodes,
          serifNodes,
          forbiddenGlyphs,
          visibleGroupLabels,
        };
      });

      expect(audit.fontFamilies).toHaveLength(1);
      for (const sz of audit.sizes) {
        expect(ALLOWED_FONT_SIZES.has(sz), `unexpected computed font-size ${sz} on ${path}`).toBe(
          true,
        );
      }
      expect(audit.boldNodes).toEqual([]);
      expect(audit.serifNodes).toEqual([]);
      expect(audit.forbiddenGlyphs).toEqual([]);
      expect(audit.visibleGroupLabels).toBe(0);
    }
  });

  test("keeps dashboard and table layout shift near zero under delayed API responses", async ({
    page,
  }) => {
    await page.addInitScript(() => {
      const w = window as unknown as {
        __cls: number;
        __clsSources: Array<{ value: number; nodes: string[] }>;
        __drainCls: () => { cls: number; sources: Array<{ value: number; nodes: string[] }> };
      };
      w.__cls = 0;
      w.__clsSources = [];
      const record = (entries: PerformanceEntryList) => {
        for (const entry of entries) {
          const ls = entry as PerformanceEntry & {
            value?: number;
            hadRecentInput?: boolean;
            sources?: Array<{ node?: Element }>;
          };
          if (!ls.hadRecentInput && typeof ls.value === "number") {
            w.__cls += ls.value;
            w.__clsSources.push({
              value: ls.value,
              nodes: (ls.sources ?? []).map((s) =>
                s.node
                  ? `${s.node.tagName}[data-slot=${s.node.getAttribute("data-slot") ?? ""}]`
                  : "null",
              ),
            });
          }
        }
      };
      const obs = new PerformanceObserver((list) => record(list.getEntries()));
      obs.observe({ type: "layout-shift", buffered: true });
      w.__drainCls = () => {
        record(obs.takeRecords());
        return { cls: w.__cls, sources: w.__clsSources };
      };
    });

    await mockApi(page, { persona: "tenantAdmin" });
    await page.route("**/api/v1/usage/daily**", async (route) => {
      await new Promise((r) => setTimeout(r, 120));
      await route.fallback();
    });
    await page.route("**/api/v1/instances**", async (route) => {
      await new Promise((r) => setTimeout(r, 120));
      await route.fallback();
    });

    const measureSettledCls = () =>
      page.evaluate(async () => {
        await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
        const w = window as unknown as {
          __drainCls: () => { cls: number; sources: Array<{ value: number; nodes: string[] }> };
        };
        return w.__drainCls();
      });

    await page.goto("./t/acme");
    await expect(page.getByText("今日唤醒 4 次")).toBeVisible();
    await expect(page.locator("[data-slot=skeleton]")).toHaveCount(0);
    const dashboardMetrics = await measureSettledCls();
    expect(dashboardMetrics.cls, JSON.stringify(dashboardMetrics.sources)).toBeLessThan(0.05);

    await page.goto("./t/acme/instances");
    await expect(page.getByRole("link", { name: "bob-dev" })).toBeVisible();
    await expect(page.locator("[data-slot=skeleton]")).toHaveCount(0);
    const tableMetrics = await measureSettledCls();
    expect(tableMetrics.cls, JSON.stringify(tableMetrics.sources)).toBeLessThan(0.05);
  });

  test("renders visible keyboard focus indicators on metric links and section tabs", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme");
    await expect(page.getByRole("link", { name: /^实例/ }).last()).toBeVisible();

    const metricLink = page.getByRole("link", { name: /^执行目标/ });
    await metricLink.focus();
    await page.keyboard.press("Tab");
    const focusedMetric = page.locator("a.group\\/metric:focus-visible");
    await expect(focusedMetric).toHaveCount(1);
    const metricFocusRing = await focusedMetric.locator("> div").evaluate((el) => {
      return getComputedStyle(el).boxShadow;
    });
    expect(metricFocusRing).not.toBe("none");

    await page.goto("./t/acme/targets");
    const tabLink = page.getByRole("navigation", { name: "同组页面" }).getByRole("link").first();
    await tabLink.focus();
    await page.keyboard.press("Tab");
    const focusedTab = page
      .getByRole("navigation", { name: "同组页面" })
      .locator("a:focus-visible");
    await expect(focusedTab).toHaveCount(1);
    const tabOutline = await focusedTab.evaluate((el) => {
      const s = getComputedStyle(el);
      return { style: s.outlineStyle, width: s.outlineWidth };
    });
    expect(tabOutline.style).not.toBe("none");
    expect(tabOutline.width).not.toBe("0px");
  });

  for (const mode of ["light", "dark"] as const) {
    for (const color of COLOR_THEMES) {
      test(`WCAG AA contrast holds for ${mode}/${color}`, async ({ page }) => {
        await page.addInitScript(
          ({ m, c }) =>
            localStorage.setItem("opengent:theme", JSON.stringify({ mode: m, color: c })),
          { m: mode, c: color },
        );
        await mockApi(page, { persona: "tenantAdmin" });
        await page.goto("./t/acme");
        await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
        await expect(page.locator("[data-slot=skeleton]")).toHaveCount(0);

        const result = await new AxeBuilder({ page }).withTags(WCAG_AA).analyze();
        const violations: string[] = [];
        for (const v of result.violations) {
          for (const n of v.nodes) {
            const target = n.target.join(" ");
            if (
              v.id === "label-content-name-mismatch" &&
              (await page.locator(target).locator(INITIALS_AVATAR).count()) > 0
            ) {
              continue;
            }
            violations.push(`${v.id}: ${target}`);
          }
        }
        expect(violations).toEqual([]);
      });
    }
  }
});
