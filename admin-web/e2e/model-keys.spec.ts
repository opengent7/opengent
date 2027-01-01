import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";
import { memberKey, mockModelKeys } from "./mockModelKeys";

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem("opengent:locale", "en-US"));
});

test("a member creates, rotates and revokes a model API key shown only once", async ({ page }) => {
  await mockApi(page, { persona: "member" });
  const state = await mockModelKeys(page);
  await page.goto("./account/model-keys");
  await expect(page.getByRole("heading", { name: "Model API keys" })).toBeVisible();
  await expect(page.getByText("No model API keys", { exact: true })).toBeVisible();

  await page.getByRole("button", { name: "Create model API key" }).first().click();
  const create = page.getByRole("dialog", { name: "Create model API key" });
  await create.getByRole("button", { name: "Create", exact: true }).click();
  await expect(create.getByText("Select a project.")).toBeVisible();
  await create.getByRole("combobox", { name: "Project" }).click();
  await page.getByRole("option", { name: "Web", exact: true }).click();
  await create.getByLabel("Name", { exact: true }).fill("laptop");
  await expect(create.getByLabel("Lifetime (days)")).toHaveValue("30");
  await create.getByLabel("Lifetime (days)").fill("61");
  await create.getByRole("button", { name: "Create", exact: true }).click();
  await expect(create.getByText("Enter a whole number of days between 1 and 60.")).toBeVisible();
  await create.getByLabel("Lifetime (days)").fill("7");
  await create.getByLabel("Allowed models").fill("claude-*, gpt-5");
  await create.getByRole("button", { name: "Create", exact: true }).click();

  const once = page.getByRole("dialog", { name: "Save your model API key" });
  await expect(once.getByRole("textbox", { name: "Key", exact: true })).toHaveValue(
    "ogvk.mvk_1.only_shown_once_k001",
  );
  await expect(once.getByRole("textbox", { name: "Anthropic Messages URL" })).toHaveValue(
    "https://models.example.test/m/anthropic",
  );
  expect(state.writes[0]).toMatchObject({
    key: "POST /me/model-keys",
    tenant: "acme",
    body: {
      project_id: "prj_web",
      name: "laptop",
      ttl_days: 7,
      model_patterns: ["claude-*", "gpt-5"],
    },
  });
  await once.getByRole("button", { name: "Done" }).click();
  await expect(once).toHaveCount(0);
  const row = page.getByRole("row", { name: /laptop/ });
  await expect(row).toContainText("ogvk.…k001");
  await expect(row).toContainText("Active");
  await expect(page.locator("body")).not.toContainText("only_shown_once");

  await row.getByRole("button", { name: "Rotate" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Rotate" }).click();
  await expect(once.getByRole("textbox", { name: "Key", exact: true })).toHaveValue(
    "ogvk.mvk_1.only_shown_once_r001",
  );
  await once.getByRole("button", { name: "Done" }).click();
  await expect(row).toContainText("ogvk.…r001");

  await row.getByRole("button", { name: "Revoke" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Revoke" }).click();
  await expect(row).toContainText("Revoked");
  await expect(row).toContainText("Revoked by owner");
  await expect(row.getByRole("button", { name: "Revoke" })).toHaveCount(0);
});

test("a member cannot create keys while the tenant policy is off", async ({ page }) => {
  await mockApi(page, { persona: "member" });
  await mockModelKeys(page, { enabled: false });
  await page.goto("./account/model-keys");
  await expect(
    page.getByText("Model API keys are off for this tenant.", { exact: false }),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Create model API key" }).first()).toBeDisabled();
});

test("a tenant admin lists members' keys and revokes one", async ({ page }) => {
  await mockApi(page, { persona: "tenantAdmin" });
  const state = await mockModelKeys(page, { keys: [memberKey()] });
  await page.goto("./t/acme/config/model-virtual-keys");
  const row = page.getByRole("row", { name: /bob@example.com/ });
  await expect(row).toContainText("ogvk.…b0b0");
  await expect(row).toContainText("claude-*");
  await expect(row.getByRole("button", { name: "Rotate" })).toHaveCount(0);
  await row.getByRole("button", { name: "Revoke" }).click();
  const confirm = page.getByRole("alertdialog");
  await expect(confirm).toContainText("bob@example.com");
  await confirm.getByRole("button", { name: "Revoke" }).click();
  await expect(row).toContainText("Revoked by an admin");
  expect(state.writes).toContainEqual(
    expect.objectContaining({
      key: "POST /model-gateway/virtual-keys/mvk_other:revoke",
      tenant: "acme",
    }),
  );
});

test("the tenant admin turns model API keys on in the security policy", async ({ page }) => {
  const state = await mockApi(page, { persona: "tenantAdmin" });
  await page.goto("./t/acme/config/model-gateway?drawer=settings");
  const drawer = page.getByRole("dialog");
  await drawer.getByRole("switch", { name: "Allow model API keys" }).click();
  const maxTTL = drawer.getByLabel("Maximum model API key lifetime (days)");
  await maxTTL.fill("400");
  await expect(drawer.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
  await maxTTL.blur();
  await expect(drawer.getByText("Enter a whole number of days between 1 and 365.")).toBeVisible();
  await maxTTL.fill("30");
  await drawer.getByRole("button", { name: "Save", exact: true }).click();
  await expect
    .poll(() => state.securityPolicy)
    .toMatchObject({
      allow_model_virtual_keys: true,
      model_virtual_key_max_ttl_days: 30,
    });
});
