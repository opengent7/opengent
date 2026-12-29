import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem("opengent:locale", "en-US"));
});

test("creates a project service account and shows generated and rotated keys only once", async ({
  page,
}) => {
  const state = await mockApi(page, { persona: "tenantAdmin" });
  await page.goto("./t/acme/service-accounts");
  await page.getByRole("button", { name: "Create service account", exact: true }).first().click();
  const create = page.getByRole("dialog", { name: "Create service account", exact: true });
  await create.getByLabel("Name", { exact: true }).fill("Release bot");
  await create.getByLabel("Description", { exact: true }).fill("Project release automation");
  await create.getByLabel("Role", { exact: true }).click();
  await page.getByRole("option", { name: "Project administrator", exact: true }).click();
  await create.getByRole("button", { name: "Create service account", exact: true }).click();
  expect(state.serviceAccounts).toHaveLength(0);
  await create.getByRole("checkbox", { name: "Web", exact: true }).check();
  await create.getByRole("checkbox", { name: "Write", exact: true }).check();
  await create.getByRole("button", { name: "Create service account", exact: true }).click();

  const detail = page.getByRole("dialog", { name: "Release bot", exact: true });
  await expect(detail).toBeVisible();
  expect(state.serviceAccounts[0]).toMatchObject({
    name: "Release bot",
    description: "Project release automation",
    role: "project_admin",
    project_ids: ["prj_web"],
    scopes: ["read", "write"],
  });
  await detail.getByRole("button", { name: "Generate key", exact: true }).click();
  const generate = page.getByRole("dialog", { name: "Generate key", exact: true });
  await generate.getByLabel("Name", { exact: true }).fill("Production");
  await expect(generate.getByLabel("Expiry (days)")).toHaveValue("90");
  await generate.getByRole("button", { name: "Create", exact: true }).click();

  const once = page.getByRole("dialog", { name: "Save your token", exact: true });
  await expect(
    once.getByText("Copy this token now. You won't be able to see it again."),
  ).toBeVisible();
  await expect(once.getByLabel("Token", { exact: true })).toHaveValue(
    "ogk_test_only_shown_once_0001",
  );
  await expect(once.getByRole("button", { name: "Copy", exact: true })).toBeVisible();
  await once.getByRole("button", { name: "Done", exact: true }).click();
  await expect(once).toHaveCount(0);
  const production = detail.getByRole("row", { name: /Production/ });
  await expect(production).toContainText("ogk_test…0001");
  expect(state.serviceAccountKeys.sa_1?.[0]).not.toHaveProperty("token");

  await production.getByRole("button", { name: "Rotate key", exact: true }).click();
  const rotate = page.getByRole("dialog", { name: "Rotate key", exact: true });
  await rotate.getByLabel("Name", { exact: true }).fill("Replacement");
  await expect(rotate.getByLabel("Overlap (hours)")).toHaveValue("24");
  await rotate.getByRole("button", { name: "Rotate", exact: true }).click();
  await expect(once.getByLabel("Token", { exact: true })).toHaveValue(
    "ogk_test_only_shown_once_0002",
  );
  await once.getByRole("button", { name: "Done", exact: true }).click();
  expect(state.writes).toContainEqual({
    key: "POST /service-accounts/sa_1/keys",
    body: { name: "Replacement", expires_in_days: 90, rotate_from: "tok_1", overlap_hours: 24 },
  });

  await expect(page).toHaveURL(/account=sa_1/);
  await page.reload();
  await expect(detail).toBeVisible();
  await expect(detail.getByRole("row", { name: /Production/ })).toContainText("ogk_test…0001");
  await expect(detail.getByRole("row", { name: /Replacement/ })).toContainText("ogk_test…0002");
  await expect(page.getByLabel("Token", { exact: true })).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("only_shown_once");

  await detail
    .getByRole("row", { name: /Production/ })
    .getByRole("button", { name: "Revoke key", exact: true })
    .click();
  await page
    .getByRole("alertdialog")
    .getByRole("button", { name: "Revoke key", exact: true })
    .click();
  await expect(detail.getByRole("row", { name: /Production/ })).toHaveCount(0);
  expect(state.serviceAccounts[0]?.key_count).toBe(1);
});

for (const persona of ["tenantAdmin", "superAdmin"] as const) {
  test(`creates a personal token from the ${persona} user menu and forgets its secret`, async ({
    page,
  }) => {
    const state = await mockApi(page, { persona });
    await page.goto(persona === "tenantAdmin" ? "./t/acme" : "./platform");
    await page.getByRole("button", { name: "User menu", exact: true }).click();
    await page.getByRole("menuitem", { name: "API tokens", exact: true }).click();
    await expect(page).toHaveURL(/\/admin\/account\/api-tokens$/);
    await page.getByRole("button", { name: "Create API token", exact: true }).first().click();
    const create = page.getByRole("dialog", { name: "Create API token", exact: true });
    await create.getByLabel("Name", { exact: true }).fill("Local scripts");
    await create.getByRole("checkbox", { name: "Write", exact: true }).check();
    await expect(create.getByLabel("Expiry (days)")).toHaveValue("90");
    await create.getByRole("button", { name: "Create", exact: true }).click();

    const once = page.getByRole("dialog", { name: "Save your token", exact: true });
    await expect(once.getByLabel("Token", { exact: true })).toHaveValue(
      "ogt_test_only_shown_once_0001",
    );
    await once.getByRole("button", { name: "Done", exact: true }).click();
    await expect(page.getByRole("row", { name: /Local scripts/ })).toContainText("ogt_test…0001");
    expect(state.personalTokens[0]).not.toHaveProperty("token");
    expect(state.writes).toContainEqual({
      key: "POST /me/api-tokens",
      body: { name: "Local scripts", scopes: ["read", "write"], expires_in_days: 90 },
    });

    await page.getByRole("button", { name: "Create API token", exact: true }).first().click();
    await expect(create.getByLabel("Name", { exact: true })).toHaveValue("");
    await expect(page.getByLabel("Token", { exact: true })).toHaveCount(0);
    await create.getByRole("button", { name: "Cancel", exact: true }).click();
    await page.reload();
    await expect(page.getByRole("row", { name: /Local scripts/ })).toContainText("ogt_test…0001");
    await expect(page.getByLabel("Token", { exact: true })).toHaveCount(0);
    await expect(page.locator("body")).not.toContainText("only_shown_once");
    await page
      .getByRole("row", { name: /Local scripts/ })
      .getByRole("button", { name: "Revoke", exact: true })
      .click();
    await page
      .getByRole("alertdialog")
      .getByRole("button", { name: "Revoke", exact: true })
      .click();
    await expect(page.getByRole("row", { name: /Local scripts/ })).toHaveCount(0);
    expect(state.personalTokens).toHaveLength(0);
  });
}

test("project administrators cannot enter service account administration", async ({ page }) => {
  await mockApi(page, { persona: "projectAdmin" });
  await page.goto("./t/acme/projects");
  await expect(page.getByRole("link", { name: "Service accounts", exact: true })).toHaveCount(0);
  await page.goto("./t/acme/service-accounts");
  await expect(page).toHaveURL(/\/admin\/t\/acme\/projects$/);
  await expect(
    page.getByRole("button", { name: "Create service account", exact: true }),
  ).toHaveCount(0);
});
