import { expect, test } from "@playwright/test";

import { mockAgentEval } from "./mockAgentEval";
import { mockApi } from "./mockApi";

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem("opengent:locale", "en-US"));
});

test("tenant admin runs end-to-end AgentEval suite, 3-tier capture, async multi-turn trial, payloads, fixture approval, and A/B summary", async ({
  page,
}) => {
  await mockApi(page, { persona: "tenantAdmin" });
  const evalState = await mockAgentEval(page);

  await page.goto("./t/acme/eval");
  await expect(page.getByRole("heading", { name: "Evals" })).toBeVisible();
  await expect(page.getByText("No eval suites yet")).toBeVisible();

  await page.getByRole("button", { name: "New eval suite" }).first().click();
  const createDlg = page.getByRole("dialog", { name: "Create eval suite" });
  await createDlg.getByRole("combobox", { name: "Project" }).click();
  await page.getByRole("option", { name: "Web", exact: true }).click();
  await createDlg.getByLabel("Suite name").fill("checkout-regression");
  await createDlg
    .getByLabel("Repository URL or snapshot ID")
    .fill("https://github.com/opengent/demo.git@deadbeef");
  await createDlg.getByLabel("Starting code digest (optional)").fill("deadbeef");
  await createDlg.getByLabel("Verification command ID").fill("verify-unit");
  await createDlg.getByLabel(/Command and arguments/).fill("go test ./...");
  await createDlg.getByRole("button", { name: "Create suite" }).click();
  await expect(createDlg).toHaveCount(0);

  const suiteRow = page.getByRole("row", { name: /checkout-regression/ });
  await expect(suiteRow).toContainText("go test ./...");
  await expect(suiteRow).toContainText("Off (capture round 0)");

  await suiteRow.getByRole("link", { name: "checkout-regression" }).click();
  await expect(page.getByRole("heading", { name: "checkout-regression" })).toBeVisible();

  const captureSwitch = page.getByRole("switch", { name: "Enable content capture for this suite" });
  await expect(captureSwitch).not.toBeChecked();
  await captureSwitch.click();
  await expect(captureSwitch).toBeChecked();

  await page.getByRole("button", { name: "Start run" }).first().click();
  const runDlg = page.getByRole("dialog", { name: "Start A/B eval run" });
  await runDlg.getByRole("combobox", { name: "Route group #1" }).click();
  await page.getByRole("option", { name: /Claude Sonnet/ }).click();
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await runDlg.getByRole("combobox", { name: "Route group #2" }).click();
  await page.getByRole("option", { name: /GPT-5 Codex/ }).click();
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await runDlg.getByRole("button", { name: "Start run" }).click();
  await expect(runDlg).toHaveCount(0);

  await expect(page.getByText("No live requests duplicated")).toBeVisible();
  await expect(page.getByText("Existing tenant machines only")).toBeVisible();

  await page.getByRole("button", { name: "Create trial" }).first().click();
  const claimDlg = page.getByRole("dialog", { name: "Create trial" });
  await claimDlg.getByRole("combobox", { name: "Machine" }).click();
  await page.getByRole("option").first().click();
  await claimDlg.getByLabel("Maximum turns (1–25)").fill("4");
  await claimDlg.getByLabel("Task prompt").fill("Fix hello.txt and run tests");
  await claimDlg.getByRole("button", { name: "Create trial" }).click();
  await expect(claimDlg).toHaveCount(0);

  expect(evalState.writes).toContainEqual(
    expect.objectContaining({
      key: expect.stringMatching(/^POST \/eval\/runs\/evr_\d+\/trials$/),
      tenant: "acme",
      body: expect.objectContaining({
        auto_drive: true,
        agent_driver: "coding_agent_loop",
        max_turns: 4,
        task_prompt: "Fix hello.txt and run tests",
      }),
    }),
  );

  const trialRow = page.getByRole("row", { name: /control/ }).last();
  await expect(trialRow).toContainText("Passed");
  await expect(trialRow).toContainText("Executed");
  await expect(trialRow).toContainText("3 requests");

  await trialRow.getByRole("button", { name: "Details" }).click();
  const sheet = page.getByRole("dialog");
  await expect(sheet.getByRole("heading", { name: "Grading results" })).toBeVisible();
  await expect(sheet.getByText("/workspace/.opengent/verify/verify-unit.log")).toBeVisible();
  await sheet.getByRole("button", { name: "View captured content" }).click();
  await expect(sheet.getByText("Fix hello.txt")).toBeVisible();

  await sheet.getByRole("button", { name: "Create recorded sample from this trial" }).click();
  const fixDlg = page.getByRole("dialog", { name: "Create recorded sample" });
  await fixDlg.getByLabel("Sample name").fill("baseline-fix");
  await fixDlg.getByRole("button", { name: "Create sample" }).click();
  await expect(fixDlg).toHaveCount(0);

  await page.keyboard.press("Escape");

  await page.getByRole("button", { name: "Create trial" }).first().click();
  const claim2 = page.getByRole("dialog", { name: "Create trial" });
  await claim2.getByRole("combobox", { name: "Variant" }).click();
  await page.getByRole("option", { name: /candidate/ }).click();
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await claim2.getByRole("combobox", { name: "Machine" }).click();
  await page.getByRole("option").first().click();
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await claim2.getByRole("switch", { name: "Execute in the background after creation" }).click();
  await claim2.getByRole("button", { name: "Create trial" }).click();
  await expect(claim2).toHaveCount(0);

  const candidateRow = page.getByRole("row", { name: /candidate/ }).last();
  await candidateRow.getByRole("button", { name: "Execute" }).click();
  const driveDlg = page.getByRole("dialog", { name: /Execute trial/ });
  await driveDlg.getByRole("switch", { name: /Execute in the background/ }).click();
  await driveDlg.getByLabel("Task prompt").fill("Async drive prompt");
  await driveDlg.getByRole("button", { name: "Execute in background" }).click();
  await expect(driveDlg).toHaveCount(0);
  await expect(candidateRow).toContainText("Queued");

  await candidateRow.getByRole("button", { name: "Complete" }).click();
  const completeDlg = page.getByRole("dialog", { name: /Complete trial/ });
  await completeDlg.getByRole("button", { name: "Complete and release sandbox" }).click();
  await expect(completeDlg).toHaveCount(0);
  await expect(candidateRow).toContainText("Passed");

  await page.getByRole("button", { name: "Finish run" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Finish run" }).click();
  await expect(page.getByText("Completed").first()).toBeVisible();
  await expect(page.getByRole("row", { name: /control/ }).first()).toContainText("100%");

  await page.getByRole("link", { name: "Back to suite" }).click();
  await page.getByRole("tab", { name: /Recorded samples/ }).click();
  const fixRow = page.getByRole("row", { name: /baseline-fix/ });
  await expect(fixRow).toContainText("Pending approval");
  await fixRow.getByRole("button", { name: "Approve" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Approve" }).click();
  await expect(fixRow).toContainText("Approved");

  await page.getByRole("switch", { name: "Enable content capture for this suite" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Disable and delete" }).click();
  await expect(page.getByText("Capture round: 1")).toBeVisible();
});

test("non-admin auditor cannot access Agent Eval route", async ({ page }) => {
  await mockApi(page, { persona: "auditor" });
  await mockAgentEval(page);
  await page.goto("./t/acme/eval");
  await expect(page).not.toHaveURL(/\/t\/acme\/eval$/);
});
