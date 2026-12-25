import { randomUUID } from "node:crypto";

import { expect, type Page } from "@playwright/test";

import { recoveryStatePath, test } from "./memberRecoveryFixtures";
import {
  beginTurn,
  busy,
  closeClientPage,
  cloudPopoverRow,
  composer,
  disconnected,
  enter,
  marker,
  openCloudPopover,
  pickModel,
  replyPrompt,
  signInHeading,
  submitSignIn,
  send,
  threadURL,
  waitReply,
  waitVisible,
  type ModelProvider,
} from "./memberRecoverySupport";
import { checkBrowserPreview, checkTerminal, runTerminalCommand } from "./memberRecoveryStreams";

/* eslint-disable no-await-in-loop -- Real idle intervals and session revocations must be observed in order. */

const noModelReason =
  "Set E2E_MODEL_PROVIDERS to a private JSON file with a real model provider; prepare only supplies a fake provider";
const routeThreadID = (url: string) => new URL(url).pathname.split("/").at(-1);

test.skip(!recoveryStatePath, "E2E_STATE_FILE is not set");
test.skip(
  process.env.GITHUB_ACTIONS === "true",
  "M3 recovery checks run only on development or test hosts",
);
test.setTimeout(420_000);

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

test.describe("member recovery on a real Runtime (§11.4.4)", () => {
  test("network drop under 30s recovers; two clients observe the same running turn and reply", async ({
    client,
    recovery,
  }) => {
    test.skip(!recovery.providers.length, noModelReason);
    const page = client.page;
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
      await enter(observer, recovery.instanceID, {
        name: recovery.instanceName,
        email: recovery.state.member_email,
      });
      const reply = marker("NETWORK");
      const file = `/workspace/${marker("ticks")}.txt`;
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
    await closeClientPage(client.page);
    await new Promise((resolve) => setTimeout(resolve, 40_000));
    const reopened = await client.reopen();
    await enter(reopened, recovery.instanceID, {
      name: recovery.instanceName,
      email: recovery.state.member_email,
    });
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
    await closeClientPage(client.page);
    await recovery.api.action(recovery.instanceID, "hibernate");
    await recovery.api.waitState(recovery.instanceID, "hibernated");
    const page = await client.reopen({ navigate: false });
    await page.goto(url);
    const wakeAndContinue = page.getByRole("button", { name: /^(唤醒并继续|Wake and continue)$/ });
    const phases = new Set<string>();
    const wakePhases = ["唤醒中", "正在唤醒", "正在连接", "运行中"] as const;
    if (await waitVisible(wakeAndContinue, 30_000)) {
      phases.add("已休眠");
      await wakeAndContinue.click();
    } else {
      const popover = await openCloudPopover(page, recovery.state.member_email);
      const row = cloudPopoverRow(popover, recovery.instanceName);
      await expect
        .poll(
          async () => {
            const text = (await row.textContent().catch(() => "")) ?? "";
            for (const phase of ["已休眠", ...wakePhases]) {
              if (text.includes(phase)) phases.add(phase);
            }
            return phases.size > 0;
          },
          { timeout: 60_000, intervals: [100, 250, 500] },
        )
        .toBe(true);
      const wakeBtn = row.getByRole("button", { name: /^(唤醒|打开|启动|Wake|Open|Start)$/ });
      if (await waitVisible(wakeBtn, 5_000)) await wakeBtn.click();
    }
    await expect
      .poll(
        async () => {
          const text =
            (await page
              .locator("main")
              .innerText()
              .catch(() => "")) ?? "";
          for (const phase of wakePhases) {
            if (text.includes(phase)) phases.add(phase);
          }
          if (
            await composer(page)
              .isVisible()
              .catch(() => false)
          ) {
            phases.add("运行中");
            return true;
          }
          return wakePhases.some((phase) => phases.has(phase));
        },
        { timeout: 120_000, intervals: [200, 500, 1_000] },
      )
      .toBe(true);
    expect(phases.size).toBeGreaterThan(0);
    await recovery.api.waitState(recovery.instanceID, "running");
    test.info().annotations.push({ type: "wake phases", description: [...phases].join(" → ") });
    await expect
      .poll(() => routeThreadID(page.url()), { timeout: 60_000 })
      .toBe(routeThreadID(url));
    await expect(composer(page)).toHaveText(draft, { timeout: 60_000 });
  });

  test("restart while open shows restarting and reconnects", async ({ client, recovery }) => {
    const url = await seedThread(client.page, recovery.providers);
    const popover = await openCloudPopover(client.page, recovery.state.member_email);
    const row = cloudPopoverRow(popover, recovery.instanceName);
    const restarting = expect(row).toContainText(/重启中|正在重启/, { timeout: 30_000 });
    await Promise.all([restarting, recovery.api.action(recovery.instanceID, "restart")]);
    await recovery.api.waitState(recovery.instanceID, "running");
    await expect(row).toContainText("运行中", { timeout: 60_000 });
    await client.page.keyboard.press("Escape");
    await expect(disconnected(client.page)).not.toBeVisible({ timeout: 60_000 });
    await expect(client.page).toHaveURL(url);
    await expect(composer(client.page)).toBeVisible({ timeout: 60_000 });
    await runTerminalCommand(client.page, ":", marker("RECONNECTED"));
    if (recovery.providers[0]) {
      await client.page
        .getByRole("button", { name: /^(Toggle terminal drawer|切换终端抽屉)$/ })
        .click();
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
    const permissions = client.page.getByRole("button", { name: /^Permissions: / }).first();
    if ((await permissions.getAttribute("aria-label")) !== "Permissions: Supervised") {
      await permissions.click();
      await client.page.getByRole("menuitemradio", { name: "Supervised" }).first().click();
    }
    await expect(permissions).toHaveAttribute("aria-label", "Permissions: Supervised");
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
    await enter(reopened, recovery.instanceID, {
      name: recovery.instanceName,
      email: recovery.state.member_email,
    });
    await reopened.goto(url);
    await expect(approve(reopened)).toBeVisible({ timeout: 60_000 });
    await runTerminalCommand(reopened, `test ! -e ${file}`, marker("PENDING"));
    await reopened.getByRole("button", { name: "Toggle terminal drawer" }).click();
    await approve(reopened).click();
    await expect(approve(reopened)).not.toBeVisible({ timeout: 30_000 });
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
    while (Date.now() < deadline) {
      await client.page.waitForTimeout(Math.min(30_000, deadline - Date.now()));
      if (await signInHeading(client.page).isVisible()) signInPrompts++;
    }
    await runTerminalCommand(client.page, ":", marker("AFTERIDLE"));
    await expect.poll(() => refreshes, { timeout: 60_000 }).toBeGreaterThan(0);
    expect(signInPrompts).toBe(0);
    await expect(signInHeading(client.page)).not.toBeVisible();
  });

  test("revoked platform sessions prompt sign-in, purge revoked local cloud drafts (D-151 W1), and recover instance access", async ({
    client,
    recovery,
  }) => {
    const url = await seedThread(client.page, recovery.providers);
    const originalThreadID = routeThreadID(url);
    const draft = marker("UNSENT");
    const readDraftStorage = () =>
      client.page.evaluate((needle: string) => {
        const og1KeysWithDraft: string[] = [];
        let legacyContainsDraft = false;
        for (let i = 0; i < localStorage.length; i++) {
          const key = localStorage.key(i);
          if (!key) continue;
          const value = localStorage.getItem(key) ?? "";
          if (/^og1:[^:]+:\d+:composer-drafts:v1$/.test(key)) {
            if (value.includes(needle)) og1KeysWithDraft.push(key);
          } else if (key.endsWith("composer-drafts:v1") && value.includes(needle)) {
            legacyContainsDraft = true;
          }
        }
        return { og1KeysWithDraft, legacyContainsDraft };
      }, draft);
    await composer(client.page).fill(draft);
    await expect
      .poll(async () => readDraftStorage(), {
        timeout: 15_000,
        intervals: [100, 250, 500],
        message: "Cloud draft must persist into an og1 partitioned storage key before revocation",
      })
      .toEqual({
        og1KeysWithDraft: expect.arrayContaining([
          expect.stringMatching(/^og1:[^:]+:\d+:composer-drafts:v1$/),
        ]),
        legacyContainsDraft: false,
      });
    const { og1KeysWithDraft: revokedDraftKeys } = await readDraftStorage();
    expect(revokedDraftKeys.length).toBeGreaterThan(0);

    const sessions = await recovery.api.sessions();
    const browserSession = sessions.find((session) => session.id === recovery.browserSessionID);
    expect(browserSession).toBeDefined();
    expect(browserSession!.current).toBe(false);
    await recovery.api.call(`/me/sessions/${recovery.browserSessionID}`, "DELETE");
    const refreshPopover = await openCloudPopover(client.page, recovery.state.member_email);
    await refreshPopover.getByRole("button", { name: /^(刷新状态|Refresh status)$/ }).click();
    await expect(signInHeading(client.page)).toBeVisible({ timeout: 90_000 });
    await expect
      .poll(
        async () => {
          const after = await readDraftStorage();
          const revokedKeysStillPresent = await client.page.evaluate(
            (keys: string[]) => keys.filter((k) => localStorage.getItem(k) !== null),
            revokedDraftKeys,
          );
          return {
            og1KeysWithDraft: after.og1KeysWithDraft,
            legacyContainsDraft: after.legacyContainsDraft,
            revokedKeysStillPresent,
          };
        },
        {
          timeout: 30_000,
          intervals: [200, 500],
          message: "D-151 W1: revoking the platform session must purge revoked og1 draft keys",
        },
      )
      .toEqual({
        og1KeysWithDraft: [],
        legacyContainsDraft: false,
        revokedKeysStillPresent: [],
      });

    const pairings: Array<number> = [];
    client.page.on("response", (response) => {
      if (
        new URL(response.url()).pathname === `/api/v1/instances/${recovery.instanceID}:connect` &&
        response.request().method() === "POST"
      ) {
        pairings.push(response.status());
      }
    });
    await submitSignIn(client.page, recovery.state);
    await expect(client.page.getByText("无法进入实例。", { exact: true })).not.toBeVisible();
    if (recovery.providers[0]) {
      await expect
        .poll(() => routeThreadID(client.page.url()), {
          timeout: 60_000,
        })
        .toBe(originalThreadID);
    }
    if (!(await waitVisible(composer(client.page), 15_000))) {
      await enter(client.page, recovery.instanceID, {
        name: recovery.instanceName,
        email: recovery.state.member_email,
      });
    }
    await expect(composer(client.page)).toBeVisible({ timeout: 60_000 });
    await expect.poll(() => pairings.length, { timeout: 30_000 }).toBeGreaterThan(0);
    expect(pairings.every((status) => status >= 200 && status < 300)).toBe(true);
    expect(await readDraftStorage()).toEqual({
      og1KeysWithDraft: [],
      legacyContainsDraft: false,
    });
    await expect(composer(client.page)).not.toContainText(draft);
    await runTerminalCommand(client.page, ":", marker("REAUTHENTICATED"));
  });
});
