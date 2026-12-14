import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";
import { mockModelGateway, nativeProvider } from "./mockModelGateway";

test.describe("model gateway native subscriptions", () => {
  test("completes ChatGPT device-code sign-in, displays quota windows, and refreshes usage", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    gw.providers.push(
      nativeProvider({
        id: "mgw_chatgpt",
        name: "ChatGPT 订阅",
        upstream_provider: "chatgpt",
        base_api: "responses",
      }),
    );
    gw.accounts.mgw_chatgpt = [];

    let pollCount = 0;
    let refreshed = false;

    await page.route("**/api/v1/model-gateway/**", async (route) => {
      const req = route.request();
      const url = new URL(req.url());
      const path = url.pathname;

      if (
        req.method() === "POST" &&
        path.endsWith("/model-gateway/providers/mgw_chatgpt/accounts:start-device-signin")
      ) {
        const body = req.postDataJSON() as Record<string, unknown>;
        expect(body.tos_accepted).toBe(true);
        return route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            id: "mgs_e2e_1",
            provider_id: "mgw_chatgpt",
            upstream_provider: "chatgpt",
            flow_kind: "device_code",
            status: "waiting",
            user_code: "CODEX-7788",
            verification_uri: "https://auth.openai.com/codex/device",
            poll_interval_seconds: 2,
            expires_at: "2099-12-13T12:15:00Z",
            created_at: "2026-12-13T12:00:00Z",
            updated_at: "2026-12-13T12:00:00Z",
          }),
        });
      }

      if (req.method() === "GET" && path.endsWith("/model-gateway/device-signins/mgs_e2e_1")) {
        pollCount += 1;
        if (pollCount === 1) {
          return route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({
              id: "mgs_e2e_1",
              provider_id: "mgw_chatgpt",
              upstream_provider: "chatgpt",
              flow_kind: "device_code",
              status: "waiting",
              user_code: "CODEX-7788",
              verification_uri: "https://auth.openai.com/codex/device",
              poll_interval_seconds: 2,
              expires_at: "2099-12-13T12:15:00Z",
              created_at: "2026-12-13T12:00:00Z",
              updated_at: "2026-12-13T12:00:00Z",
            }),
          });
        }
        gw.accounts.mgw_chatgpt = [
          {
            id: "mga_sub_e2e",
            provider_id: "mgw_chatgpt",
            account_label: "u***@example.com",
            auth_kind: "oauth_subscription",
            status: "active",
            credential_last4: "7f8a",
            external_account_ref: "acct_e2e",
            plan_type: "plus",
            quota_snapshot: {
              plan_type: "plus",
              windows: [
                {
                  name: "5h",
                  used_percent: 25,
                  window_seconds: 18000,
                  resets_at: "2026-12-13T17:00:00Z",
                },
              ],
            },
            limits: {},
            created_at: "2026-12-13T12:00:00Z",
            updated_at: "2026-12-13T12:00:05Z",
          },
        ];
        return route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify({
            id: "mgs_e2e_1",
            provider_id: "mgw_chatgpt",
            upstream_provider: "chatgpt",
            flow_kind: "device_code",
            status: "completed",
            verification_uri: "https://auth.openai.com/codex/device",
            poll_interval_seconds: 2,
            account_id: "mga_sub_e2e",
            expires_at: "2099-12-13T12:15:00Z",
            created_at: "2026-12-13T12:00:00Z",
            updated_at: "2026-12-13T12:00:05Z",
          }),
        });
      }

      if (
        req.method() === "POST" &&
        path.endsWith("/model-gateway/accounts/mga_sub_e2e:refresh-usage")
      ) {
        refreshed = true;
        const updated = {
          ...gw.accounts.mgw_chatgpt![0]!,
          quota_snapshot: {
            plan_type: "plus",
            windows: [
              {
                name: "5h",
                used_percent: 60,
                window_seconds: 18000,
                resets_at: "2026-12-13T17:00:00Z",
              },
            ],
          },
        };
        gw.accounts.mgw_chatgpt = [updated];
        return route.fulfill({
          status: 200,
          contentType: "application/json",
          body: JSON.stringify(updated),
        });
      }

      return route.fallback();
    });

    await page.goto("./t/acme/config/model-gateway/mgw_chatgpt");
    await expect(page.getByRole("heading", { name: "ChatGPT 订阅" })).toBeVisible();

    await page.getByRole("button", { name: "设备码登录" }).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByRole("button", { name: "发起登录" })).toBeDisabled();
    await dialog.getByRole("checkbox").click();
    await dialog.getByRole("button", { name: "发起登录" }).click();

    await expect(dialog.getByTestId("device-user-code")).toHaveText("CODEX-7788");
    // Dialog auto-polls and closes on completed, revealing the new account row with quota windows.
    await expect(dialog).toBeHidden({ timeout: 10_000 });

    const row = page.getByRole("row", { name: /u\*\*\*@example\.com/ });
    await expect(row).toContainText("plus");
    await expect(row).toContainText("已用 25%");
    await expect(row.getByRole("button", { name: "轮换 Key" })).toBeHidden();

    await row.getByRole("button", { name: "刷新额度" }).click();
    await expect(row).toContainText("已用 60%");
    expect(refreshed).toBe(true);
  });
});
