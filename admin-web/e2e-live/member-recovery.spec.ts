import { randomUUID } from "node:crypto";

import { expect, type Page } from "@playwright/test";

import { recoveryStatePath, test } from "./memberRecoveryFixtures";
import {
  busy,
  closeClientPage,
  composer,
  disconnected,
  enter,
  instanceRow,
  pickModel,
  replyPrompt,
  signInHeading,
  submitSignIn,
  send,
  waitReply,
  type ModelProvider,
} from "./memberRecoverySupport";
import { checkBrowserPreview, checkTerminal, runTerminalCommand } from "./memberRecoveryStreams";

/* eslint-disable no-await-in-loop -- Real idle intervals and session revocations must be observed in order. */

const noModelReason =
  "Set E2E_MODEL_PROVIDERS to a private JSON file with a real model provider; prepare only supplies a fake provider";
const threadURL = /\/[0-9a-f-]{36}\/[0-9a-f-]{36}$/i;
const routeThreadID = (url: string) => new URL(url).pathname.split("/").at(-1);

// These tests are intentionally only selected by the manual E2E_M3 entry point.
test.skip(!recoveryStatePath, "E2E_STATE_FILE is not set");
test.skip(
  process.env.GITHUB_ACTIONS === "true",
  "M3 recovery checks run only on development or test hosts",
);
test.setTimeout(420_000);

async function fullAccess(page: Page) {
  const supervised = page.getByText("Supervised", { exact: true }).first();
  if (await supervised.isVisible()) {
    await supervised.click();
    await page.getByText("Full access", { exact: true }).first().click();
  }
}

async function beginTurn(page: Page, provider: ModelProvider, command: string, marker: string) {
  await pickModel(page, provider);
  await fullAccess(page);
  await send(
    page,
    `Run exactly this shell command and wait for it to finish successfully: ${command}\nThen ${replyPrompt(marker)}`,
  );
  await expect(page).toHaveURL(threadURL, { timeout: 60_000 });
  await expect(busy(page)).toBeVisible({ timeout: 60_000 });
}

async function seedThread(page: Page, providers: ModelProvider[]) {
  if (providers[0]) {
    const marker = `SEED${randomUUID().replaceAll("-", "")}`;
    await pickModel(page, providers[0]);
    await send(page, replyPrompt(marker));
    await expect(page).toHaveURL(threadURL, { timeout: 60_000 });
    await waitReply(page, marker);
  } else {
    test.info().annotations.push({
      type: "coverage",
      description:
        "No real model: checks the last draft route/composer; persisted-thread recovery additionally runs with E2E_MODEL_PROVIDERS",
    });
  }
  return page.url();
}

function marker(prefix: string) {
  return `${prefix}${randomUUID().replaceAll("-", "")}`;
}

// Separate tests share one instance, but each constructs its own workspace. One
// failed model scenario must not prevent the model-independent scenarios running.
test.describe("member recovery on a real Runtime (§11.4.4)", () => {
  test("network drop under 30s recovers; two clients observe the same running turn and reply", async ({
    client,
    recovery,
  }) => {
    test.skip(!recovery.providers.length, noModelReason);
    const page = client.page;
    // Independent pages have independent Runtime transports, but must share the
    // rotating refresh cookie and Web Lock. Copying cookies into another context
    // lets its refresh invalidate the original context's next page load.
    const observer = await recovery.context.newPage();
    const network = await recovery.context.newCDPSession(page);
    const setOffline = (offline: boolean) =>
      network.send("Network.emulateNetworkConditions", {
        offline,
        latency: 0,
        downloadThroughput: -1,
        uploadThroughput: -1,
      });
    try {
      await network.send("Network.enable");
      await observer.goto("/");
      await enter(observer, recovery.instanceID);
      const reply = marker("NETWORK");
      const file = `/workspace/${marker("ticks")}.txt`;
      // Long enough to join the second client and inject a bounded outage.
      await beginTurn(
        page,
        recovery.providers[0]!,
        `for i in $(seq 1 60); do echo tick >> ${file}; sleep 1; done`,
        reply,
      );
      const url = page.url();
      await observer.goto(url);
      await expect(composer(observer)).toBeVisible({ timeout: 60_000 });
      await expect(busy(observer)).toBeVisible({ timeout: 30_000 });
      await expect(busy(page)).toBeVisible();
      const offlineAt = Date.now();
      await setOffline(true);
      try {
        await expect(disconnected(page)).toBeVisible({ timeout: 18_000 });
        // The other client remains connected while the first is offline.
        await expect(busy(observer)).toBeVisible();
        await expect(disconnected(observer)).not.toBeVisible();
      } finally {
        await setOffline(false);
      }
      expect(Date.now() - offlineAt).toBeLessThan(30_000);
      await expect(disconnected(page)).not.toBeVisible({ timeout: 60_000 });
      await Promise.all([waitReply(page, reply), waitReply(observer, reply)]);
      await expect(observer).toHaveURL(url);
      await runTerminalCommand(page, `test "$(wc -l < ${file})" -eq 60`, marker("FILECHECK"));
    } finally {
      await network.detach();
      await observer.close();
    }
  });

  test("closing a client mid-turn and reopening shows the completed result", async ({
    client,
    recovery,
  }) => {
    test.skip(!recovery.providers.length, noModelReason);
    const reply = marker("CLOSED");
    const file = `/workspace/${marker("closed")}.txt`;
    await beginTurn(client.page, recovery.providers[0]!, `sleep 30; printf done > ${file}`, reply);
    const url = client.page.url();
    // Close the tab: this loses its live transport while retaining this browser's login.
    await closeClientPage(client.page);
    await new Promise((resolve) => setTimeout(resolve, 40_000));
    const reopened = await client.reopen();
    await enter(reopened, recovery.instanceID);
    await reopened.goto(url);
    await waitReply(reopened, reply);
    await runTerminalCommand(reopened, `test "$(cat ${file})" = done`, marker("FILECHECK"));
  });

  test("hibernate then enter shows waking progress and restores the last thread", async ({
    client,
    recovery,
  }) => {
    const url = await seedThread(client.page, recovery.providers);
    const draft = marker("WAKEDRAFT");
    await composer(client.page).fill(draft);
    // A connected Runtime client automatically wakes the instance on reconnect.
    // Close it before hibernating, then observe from the very first navigation:
    // background reconnect may start waking before the instance row is clicked.
    // Normal tab closure flushes the composer's debounced persistence. Playwright
    // otherwise force-closes without beforeunload and discards the pending save.
    await closeClientPage(client.page);
    await recovery.api.action(recovery.instanceID, "hibernate");
    await recovery.api.waitState(recovery.instanceID, "hibernated");
    const page = await client.reopen({ navigate: false });
    const row = instanceRow(page, recovery.instanceID);
    await page.goto("/");
    // A fast wake (a local platform resumes in about a second) can finish before the row renders, so record the
    // phases the row went through instead of requiring the transient waking label.
    const phases = new Set<string>();
    await expect
      .poll(
        async () => {
          const text = (await row.textContent().catch(() => "")) ?? "";
          for (const phase of ["已休眠", "唤醒中", "正在唤醒", "正在连接", "运行中"]) {
            if (text.includes(phase)) phases.add(phase);
          }
          return phases.has("运行中") || phases.has("唤醒中") || phases.has("正在唤醒");
        },
        { timeout: 60_000, intervals: [100, 250, 500] },
      )
      .toBe(true);
    test.info().annotations.push({ type: "wake phases", description: [...phases].join(" → ") });
    // The index route opens a fresh draft; explicit entry restores this instance's
    // saved thread after pairing. A background reconnect alone does not select it.
    await row.click();
    await recovery.api.waitState(recovery.instanceID, "running");
    await expect
      .poll(() => routeThreadID(page.url()), { timeout: 60_000 })
      .toBe(routeThreadID(url));
    await expect(composer(page)).toHaveText(draft, { timeout: 60_000 });
  });

  test("restart while open shows restarting and reconnects", async ({ client, recovery }) => {
    const url = await seedThread(client.page, recovery.providers);
    const row = instanceRow(client.page, recovery.instanceID);
    const restarting = expect(row).toContainText(/重启中|正在重启/, { timeout: 30_000 });
    await Promise.all([restarting, recovery.api.action(recovery.instanceID, "restart")]);
    await recovery.api.waitState(recovery.instanceID, "running");
    await expect(row).toContainText("运行中", { timeout: 60_000 });
    await expect(disconnected(client.page)).not.toBeVisible({ timeout: 60_000 });
    await expect(client.page).toHaveURL(url);
    await expect(composer(client.page)).toBeVisible({ timeout: 60_000 });
    // Exercise the recovered Runtime transport even without a model provider.
    await runTerminalCommand(client.page, ":", marker("RECONNECTED"));
    if (recovery.providers[0]) {
      await client.page.getByRole("button", { name: "Toggle terminal drawer" }).click();
      const reply = marker("RESTARTED");
      await pickModel(client.page, recovery.providers[0]);
      await send(client.page, replyPrompt(reply));
      await waitReply(client.page, reply);
    } else {
      test.info().annotations.push({
        type: "skip",
        description: `Post-restart agent turn: ${noModelReason}`,
      });
    }
  });

  test("Supervised approval survives reopening; approving runs the command", async ({
    client,
    recovery,
  }) => {
    test.skip(!recovery.providers.length, noModelReason);
    await pickModel(client.page, recovery.providers[0]!);
    const full = client.page.getByText("Full access", { exact: true }).first();
    if (await full.isVisible()) {
      await full.click();
      await client.page.getByText("Supervised", { exact: true }).first().click();
    }
    await expect(client.page.getByText("Supervised", { exact: true }).first()).toBeVisible();
    const file = `/workspace/${marker("approved")}.txt`;
    const reply = marker("APPROVED");
    await send(
      client.page,
      `Run this shell command: touch ${file}\nAfter it succeeds, ${replyPrompt(reply)}`,
    );
    await expect(client.page).toHaveURL(threadURL, { timeout: 60_000 });
    const approve = (page: Page) =>
      page.getByRole("button", { name: /^(Approve|Allow|Accept|Yes)(?:\s|$)/i }).first();
    await expect(approve(client.page)).toBeVisible({ timeout: 120_000 });
    const url = client.page.url();
    const reopened = await client.reopen();
    await enter(reopened, recovery.instanceID);
    await reopened.goto(url);
    await expect(approve(reopened)).toBeVisible({ timeout: 60_000 });
    await runTerminalCommand(reopened, `test ! -e ${file}`, marker("PENDING"));
    await reopened.getByRole("button", { name: "Toggle terminal drawer" }).click();
    await approve(reopened).click();
    await expect(approve(reopened)).not.toBeVisible({ timeout: 30_000 });
    // The approval contract is the command's real effect. A finished model turn
    // need not repeat our marker verbatim to prove the pending command ran.
    await runTerminalCommand(
      reopened,
      `i=0; until [ -f ${file} ]; do i=$((i+1)); [ "$i" -lt 45 ] || break; sleep 1; done; test -f ${file}`,
      marker("FILECHECK"),
    );
    await expect(busy(reopened)).not.toBeVisible({ timeout: 120_000 });
  });

  test("terminal opens without CSP violations and echoes; annotate P50/P95", async ({
    client,
  }, testInfo) => {
    await checkTerminal(client.page, testInfo);
  });

  test("browser preview renders an in-instance page; annotate key-to-frame P50/P95", async ({
    client,
  }, testInfo) => {
    // Includes T3's first-use headless Chrome download (see memberRecoveryStreams.ts).
    test.setTimeout(20 * 60_000);
    await checkBrowserPreview(client.page, testInfo);
  });

  test("silent refresh after idling past the access-token lifetime", async ({
    client,
    recovery,
  }) => {
    test.skip(
      process.env.E2E_M3_LONG !== "1",
      "Set E2E_M3_LONG=1 to idle past the access-token lifetime (default 15 minutes)",
    );
    const ttl = recovery.api.accessTokenLifetimeSeconds;
    expect(
      Number.isFinite(ttl) && ttl > 0 && ttl <= 3600,
      "Long check supports access-token lifetimes up to one hour",
    ).toBe(true);
    const idleMilliseconds = ttl * 1000 + 120_000;
    test.setTimeout(idleMilliseconds + 300_000);
    let refreshes = 0;
    let signInPrompts = 0;
    client.page.on("response", (response) => {
      if (new URL(response.url()).pathname === "/api/v1/auth/refresh" && response.ok()) refreshes++;
    });
    await recovery.api.call(`/instances/${recovery.instanceID}:keep-awake`, "POST", { hours: 1 });
    const deadline = Date.now() + idleMilliseconds;
    // Real elapsed time, not mocked browser timers. Bound each idle interval.
    while (Date.now() < deadline) {
      await client.page.waitForTimeout(Math.min(30_000, deadline - Date.now()));
      if (await signInHeading(client.page).isVisible()) signInPrompts++;
    }
    await runTerminalCommand(client.page, ":", marker("AFTERIDLE"));
    await expect.poll(() => refreshes, { timeout: 60_000 }).toBeGreaterThan(0);
    expect(signInPrompts).toBe(0);
    await expect(signInHeading(client.page)).not.toBeVisible();
  });

  test("revoked platform sessions prompt sign-in and preserve the same thread's unsent draft", async ({
    client,
    recovery,
  }) => {
    const url = await seedThread(client.page, recovery.providers);
    const originalThreadID = routeThreadID(url);
    const draft = marker("UNSENT");
    await composer(client.page).fill(draft);
    const sessions = await recovery.api.sessions();
    const browserSession = sessions.find((session) => session.id === recovery.browserSessionID);
    expect(browserSession).toBeDefined();
    expect(browserSession!.current).toBe(false);
    // Revoke only the browser session created by this fixture, never the helper
    // or the developer's other sessions on the same prepared account.
    await recovery.api.call(`/me/sessions/${recovery.browserSessionID}`, "DELETE");
    // Enter makes a platform request, so rejection is observed without reloading
    // or overwriting the local draft (a reload could hide the actual regression).
    await instanceRow(client.page, recovery.instanceID).click();
    await expect(signInHeading(client.page)).toBeVisible({ timeout: 90_000 });
    await submitSignIn(client.page, recovery.state);
    // Login remounts the old composer before pairing finishes. Observe the
    // connection itself, then allow the new environment ID but require the same
    // thread and its exact unsent text after draft-key migration.
    const row = instanceRow(client.page, recovery.instanceID);
    const connecting = expect(row).toContainText("正在连接", { timeout: 30_000 });
    const connected = client.page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === `/api/v1/instances/${recovery.instanceID}:connect` &&
        response.request().method() === "POST",
      { timeout: 30_000 },
    );
    const [response] = await Promise.all([connected, connecting, row.click()]);
    expect(response.ok()).toBe(true);
    await expect(row).toContainText("运行中", { timeout: 60_000 });
    await expect(client.page.getByText("无法进入实例。", { exact: true })).not.toBeVisible();
    await expect
      .poll(() => routeThreadID(client.page.url()), {
        timeout: 60_000,
      })
      .toBe(originalThreadID);
    await expect(client.page.getByRole("textbox", { name: "Message", exact: true })).toHaveText(
      draft,
      { timeout: 60_000 },
    );
    await runTerminalCommand(client.page, ":", marker("REAUTHENTICATED"));
  });
});
