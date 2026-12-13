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

  // 1. Navigate to Agent Eval and create a new suite.
  await page.goto("./t/acme/eval");
  await expect(page.getByRole("heading", { name: "Agent Eval" })).toBeVisible();
  await expect(page.getByText("No eval suites yet")).toBeVisible();

  await page.getByRole("button", { name: "New eval suite" }).first().click();
  const createDlg = page.getByRole("dialog", { name: "Create eval suite" });
  await createDlg.getByRole("combobox", { name: "Project" }).click();
  await page.getByRole("option", { name: "Web", exact: true }).click();
  await createDlg.getByLabel("Suite name").fill("checkout-regression");
  await createDlg
    .getByLabel("Seed reference")
    .fill("https://github.com/opengent/demo.git@deadbeef");
  await createDlg.getByLabel("Seed digest (optional)").fill("deadbeef");
  await createDlg.getByLabel("Recipe ID").fill("verify-unit");
  await createDlg.getByLabel(/Command arguments/).fill("go test ./...");
  await createDlg.getByRole("button", { name: "Create suite" }).click();
  await expect(createDlg).toHaveCount(0);

  const suiteRow = page.getByRole("row", { name: /checkout-regression/ });
  await expect(suiteRow).toContainText("go test ./...");
  await expect(suiteRow).toContainText("Off (epoch 0)");

  // 2. Open suite detail and exercise 3-tier body capture switch ON -> OFF with purge confirmation.
  await suiteRow.getByRole("link", { name: "checkout-regression" }).click();
  await expect(page.getByRole("heading", { name: "checkout-regression" })).toBeVisible();

  const captureSwitch = page.getByRole("switch", { name: "Enable suite payload capture" });
  await expect(captureSwitch).not.toBeChecked();
  await captureSwitch.click();
  await expect(captureSwitch).toBeChecked();

  // 3. Start an A/B run with 2 arms.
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

  // Lands directly on the Run Detail page with A/B comparison & D-144 guard badges.
  await expect(page.getByText("No /m/ shadow traffic")).toBeVisible();
  await expect(page.getByText("Existing tenant targets only (no Fleet scaling)")).toBeVisible();

  // 4. Claim Trial #1 with River auto_drive=true + coding_agent_loop (multi-turn).
  await page.getByRole("button", { name: "Claim trial" }).first().click();
  const claimDlg = page.getByRole("dialog", { name: "Claim eval trial" });
  await claimDlg.getByRole("combobox", { name: "Execution target" }).click();
  await page.getByRole("option").first().click();
  await claimDlg.getByLabel("Max turns (1–25)").fill("4");
  await claimDlg.getByLabel("Task prompt").fill("Fix hello.txt and run tests");
  await claimDlg.getByRole("button", { name: "Claim trial" }).click();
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

  // Verify auto-driven trial row displays Driven, Ready, Passed, and L5 ledger counts.
  const trialRow = page.getByRole("row", { name: /control/ }).last();
  await expect(trialRow).toContainText("Passed");
  await expect(trialRow).toContainText("Driven");
  await expect(trialRow).toContainText("3 req");

  // 5. Inspect Trial Detail Sheet -> verify grader metadata, L5 ledger, audited payloads, and record a fixture!
  await trialRow.getByRole("button", { name: "Inspect" }).click();
  const sheet = page.getByRole("dialog");
  await expect(sheet.getByText("Deterministic grader metadata (D-144 R2)")).toBeVisible();
  await expect(sheet.getByText("/workspace/.opengent/verify/verify-unit.log")).toBeVisible();
  await sheet.getByRole("button", { name: "Load decrypted payloads" }).click();
  await expect(sheet.getByText("Fix hello.txt")).toBeVisible();

  await sheet.getByRole("button", { name: "Record fixture from this trial" }).click();
  const fixDlg = page.getByRole("dialog", { name: "Create recorded fixture" });
  await fixDlg.getByLabel("Fixture name").fill("baseline-fix");
  await fixDlg.getByRole("button", { name: "Record fixture" }).click();
  await expect(fixDlg).toHaveCount(0);

  await page.keyboard.press("Escape");

  // 6. Claim Trial #2 manually (auto_drive=false), queue async :drive, then complete manually.
  await page.getByRole("button", { name: "Claim trial" }).first().click();
  const claim2 = page.getByRole("dialog", { name: "Claim eval trial" });
  await claim2.getByRole("combobox", { name: "Run arm" }).click();
  await page.getByRole("option", { name: /candidate/ }).click();
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await claim2.getByRole("combobox", { name: "Execution target" }).click();
  await page.getByRole("option").first().click();
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await claim2.getByRole("switch", { name: "Enable River background auto-drive" }).click();
  await claim2.getByRole("button", { name: "Claim trial" }).click();
  await expect(claim2).toHaveCount(0);

  const candidateRow = page.getByRole("row", { name: /candidate/ }).last();
  await candidateRow.getByRole("button", { name: "Drive" }).click();
  const driveDlg = page.getByRole("dialog", { name: /Drive trial/ });
  await driveDlg.getByRole("switch", { name: /Queue asynchronously via River/ }).click();
  await driveDlg.getByLabel("Task prompt").fill("Async drive prompt");
  await driveDlg.getByRole("button", { name: "Queue async drive" }).click();
  await expect(driveDlg).toHaveCount(0);
  await expect(candidateRow).toContainText("Queued");

  await candidateRow.getByRole("button", { name: "Complete" }).click();
  const completeDlg = page.getByRole("dialog", { name: /Complete trial/ });
  await completeDlg.getByRole("button", { name: "Complete & release sandbox" }).click();
  await expect(completeDlg).toHaveCount(0);
  await expect(candidateRow).toContainText("Passed");

  // 7. Finish the run and check authoritative A/B comparison table.
  await page.getByRole("button", { name: "Finish run" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Finish run" }).click();
  await expect(page.getByText("Completed").first()).toBeVisible();
  await expect(page.getByRole("row", { name: /control/ }).first()).toContainText("100%");

  // 8. Return to suite detail, approve the recorded fixture, and turn capture OFF (confirming purge).
  await page.getByRole("link", { name: "Back to suite" }).click();
  await page.getByRole("tab", { name: /Recorded fixtures/ }).click();
  const fixRow = page.getByRole("row", { name: /baseline-fix/ });
  await expect(fixRow).toContainText("Pending approval");
  await fixRow.getByRole("button", { name: "Approve" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Approve" }).click();
  await expect(fixRow).toContainText("Approved");

  await page.getByRole("switch", { name: "Enable suite payload capture" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Disable & purge" }).click();
  await expect(page.getByText("Capture epoch: 1")).toBeVisible();
});

test("non-admin auditor cannot access Agent Eval route", async ({ page }) => {
  await mockApi(page, { persona: "auditor" });
  await mockAgentEval(page);
  await page.goto("./t/acme/eval");
  await expect(page).not.toHaveURL(/\/t\/acme\/eval$/);
});
