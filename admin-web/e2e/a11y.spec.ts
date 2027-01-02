import { test } from "@playwright/test";

import { A11Y_PAGES, assertPageA11y } from "./a11yPages";

test.describe("WCAG AA (light)", () => {
  for (const spec of A11Y_PAGES) {
    test(spec.name, ({ page }) => assertPageA11y(page, spec, "light"));
  }
});
