import AxeBuilder from "@axe-core/playwright";
import type { Page } from "@playwright/test";

const WCAG_AA = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];
// external: axe-core misclassifies avatar initials as visible button text for WCAG 2.5.3.
const INITIALS_AVATAR = "[data-slot=avatar-fallback]";

export async function wcagViolations(page: Page): Promise<string[]> {
  const result = await new AxeBuilder({ page }).withTags(WCAG_AA).analyze();
  const found: string[] = [];
  for (const v of result.violations) {
    for (const n of v.nodes) {
      const target = n.target.join(" ");
      if (
        v.id === "label-content-name-mismatch" &&
        (await page.locator(target).locator(INITIALS_AVATAR).count()) > 0
      ) {
        continue;
      }
      found.push(`${v.id}: ${target} — ${n.failureSummary ?? v.help}`);
    }
  }
  return found;
}
