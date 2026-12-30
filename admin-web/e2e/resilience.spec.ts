import { expect, test } from "@playwright/test";

import { mockApi, PASSWORD } from "./mockApi";

test.describe("query cache, network, and auth lock resilience", () => {
  test("unblocks Tab 2 navigator.locks within ~5s when Tab 1 pre-logout is blackholed while preserving session isolation", async ({
    browser,
  }) => {
    const context = await browser.newContext();
    const lockProbe = await context.newPage();
    const page2 = await context.newPage();
    const page1 = await context.newPage();
    const pageErrors: string[] = [];
    page1.on("pageerror", (err) => pageErrors.push(err.message));
    page2.on("pageerror", (err) => pageErrors.push(err.message));

    try {
      await mockApi(page1, { persona: "tenantAdmin", loggedIn: true });
      await mockApi(page2, { persona: "tenantAdmin", loggedIn: true });

      await lockProbe.goto("./boot.js");
      await page2.goto("./t/acme");
      await expect(page2.getByRole("heading", { name: "概览" })).toBeVisible();
      await page1.goto("./t/acme");
      await expect(page1.getByRole("heading", { name: "概览" })).toBeVisible();

      await page1.evaluate(() => {
        localStorage.setItem("opengent:login-gen", "1");
        localStorage.setItem("opengent:logged-out:gen:1", "1");
      });

      let logoutStartedAt = 0;
      let logoutStarted!: () => void;
      const logoutInFlight = new Promise<void>((resolve) => {
        logoutStarted = resolve;
      });
      let logoutAborted = false;
      let loginCalls = 0;

      page1.on("requestfailed", (req) => {
        if (req.url().includes("/api/v1/auth/logout")) {
          logoutAborted = true;
        }
      });

      await page1.route("**/api/v1/auth/logout", async () => {
        logoutStartedAt = Date.now();
        logoutStarted();
        await new Promise(() => {});
      });
      await page1.route("**/api/v1/auth/login", async (route) => {
        loginCalls += 1;
        await route.fallback();
      });

      await page1.goto("./login");
      await page1.getByLabel("邮箱").fill("alice@example.com");
      await page1.getByLabel("密码", { exact: true }).fill(PASSWORD);

      await page1.getByRole("button", { name: "登录", exact: true }).click();
      await logoutInFlight;

      const lockQueueState = await lockProbe.evaluate(async () => {
        const w = window as unknown as { __tab2LockWait?: Promise<number> };
        const before = await navigator.locks.query();
        const held = Boolean(before.held?.some((l) => l.name === "opengent:platform-refresh"));
        w.__tab2LockWait = new Promise<number>((resolve) => {
          void navigator.locks.request("opengent:platform-refresh", async () => {
            resolve(Date.now());
          });
        });
        const after = await navigator.locks.query();
        const pending = Boolean(after.pending?.some((l) => l.name === "opengent:platform-refresh"));
        return { held, pending };
      });
      expect(lockQueueState).toEqual({ held: true, pending: true });

      await page2.bringToFront();

      const [, , tab2AcquiredAt] = await Promise.all([
        expect(page2).toHaveURL(/\/admin\/login/, { timeout: 10_000 }),
        expect(page1).toHaveURL(/\/admin\/t\/acme$/, { timeout: 12_000 }),
        lockProbe.evaluate(async () => {
          const w = window as unknown as { __tab2LockWait?: Promise<number> };
          return await w.__tab2LockWait!;
        }),
      ]);

      const unblockElapsedMs = tab2AcquiredAt - logoutStartedAt;

      expect(logoutStartedAt).toBeGreaterThan(0);
      expect(logoutAborted).toBe(true);
      expect(loginCalls).toBe(1);
      expect(unblockElapsedMs).toBeGreaterThanOrEqual(4_500);
      expect(unblockElapsedMs).toBeLessThan(12_000);

      const postLoginGen = await page1.evaluate(() => localStorage.getItem("opengent:login-gen"));
      expect(Number(postLoginGen)).toBeGreaterThan(1);
      expect(pageErrors).toEqual([]);
    } finally {
      await page1.unrouteAll({ behavior: "ignoreErrors" });
      await page2.unrouteAll({ behavior: "ignoreErrors" });
      await context.close();
    }
  });

  test("honors plain-text and oversized 429 Retry-After without cross-contaminating concurrent requests", async ({
    page,
  }) => {
    const pageErrors: string[] = [];
    page.on("pageerror", (err) => pageErrors.push(err.message));

    await mockApi(page, { persona: "tenantAdmin" });

    let statsCalls = 0;
    let statusCalls = 0;
    let notifCalls = 0;

    await page.route("**/api/v1/instance-stats", async (route) => {
      statsCalls += 1;
      await route.fulfill({
        status: 429,
        contentType: "text/plain",
        headers: { "Retry-After": "30" },
        body: "Too Many Requests",
      });
    });

    await page.route("**/api/v1/system-status", async (route) => {
      statusCalls += 1;
      await route.fulfill({
        status: 429,
        contentType: "text/plain",
        body: "Too Many Requests",
      });
    });

    const oversizedBody = JSON.stringify({
      error: {
        code: "RATE_LIMITED",
        message: "x".repeat(120_000),
      },
    });
    await page.route("**/api/v1/me/notifications*", async (route) => {
      notifCalls += 1;
      await route.fulfill({
        status: 429,
        contentType: "application/json",
        headers: { "Retry-After": "30", "X-Request-ID": "req_e2e_oversized_429" },
        body: oversizedBody,
      });
    });

    await page.goto("./t/acme");
    await expect(page.getByRole("heading", { name: "概览" })).toBeVisible();

    await expect.poll(() => statsCalls, { timeout: 5_000 }).toBe(1);
    await expect.poll(() => notifCalls, { timeout: 5_000 }).toBe(1);
    await expect.poll(() => statusCalls, { timeout: 8_000 }).toBe(3);

    expect(statsCalls).toBe(1);
    expect(notifCalls).toBe(1);
    expect(statusCalls).toBe(3);
    expect(pageErrors).toEqual([]);
  });

  test("evicts tenant cache when leaving /t/acme to /platform with zero broken UI", async ({
    page,
  }) => {
    const pageErrors: string[] = [];
    page.on("pageerror", (err) => pageErrors.push(err.message));

    await mockApi(page, { persona: "superAdmin" });

    let acmeTenantFetches = 0;
    await page.route("**/api/v1/tenants/acme", async (route) => {
      if (route.request().method() === "GET") {
        acmeTenantFetches += 1;
      }
      await route.fallback();
    });

    await page.goto("./t/acme/projects");
    await expect(page.getByRole("cell", { name: "Web", exact: true })).toBeVisible();
    expect(acmeTenantFetches).toBe(1);

    await page.getByRole("link", { name: "返回平台管理" }).click();
    await expect(page).toHaveURL(/\/admin\/platform$/);
    await expect(page.getByText("平台管理").first()).toBeVisible();

    await page.getByRole("button", { name: "切换租户" }).click();
    await page.getByRole("option", { name: "Acme" }).click();
    await expect(page).toHaveURL(/\/admin\/t\/acme$/);
    await expect(page.getByRole("heading", { name: "概览" })).toBeVisible();

    expect(acmeTenantFetches).toBe(2);
    expect(pageErrors).toEqual([]);
  });

  test("fails fast on a blackholed TCP timeout in 1 attempt instead of 3x retry freeze", async ({
    page,
  }) => {
    test.setTimeout(60_000);
    const pageErrors: string[] = [];
    page.on("pageerror", (err) => pageErrors.push(err.message));

    try {
      await mockApi(page, { persona: "tenantAdmin" });

      let listInstancesCalls = 0;
      let firstRequestAt = 0;
      let firstFailedAt = 0;
      page.on("requestfailed", (req) => {
        if (
          req.method() === "GET" &&
          req.url().includes("/api/v1/instances") &&
          firstFailedAt === 0
        ) {
          firstFailedAt = Date.now();
        }
      });

      await page.route("**/api/v1/instances*", async (route) => {
        if (route.request().method() === "GET") {
          listInstancesCalls += 1;
          if (listInstancesCalls === 1) {
            firstRequestAt = Date.now();
          }
          await new Promise(() => {});
          return;
        }
        await route.fallback();
      });

      await page.goto("./t/acme/instances");
      await expect(page.locator("[data-api-error]").first()).toBeVisible({ timeout: 40_000 });
      const alertVisibleAt = Date.now();

      await page.waitForTimeout(3_500);

      expect(firstRequestAt).toBeGreaterThan(0);
      expect(firstFailedAt).toBeGreaterThan(0);
      expect(listInstancesCalls).toBe(1);
      expect(alertVisibleAt - firstRequestAt).toBeGreaterThanOrEqual(29_000);
      expect(alertVisibleAt - firstRequestAt).toBeLessThan(40_000);
      expect(pageErrors).toEqual([]);
    } finally {
      await page.unrouteAll({ behavior: "ignoreErrors" });
    }
  });
});
