import { expect, test } from "@playwright/test";

import { mockApi, PASSWORD } from "./mockApi";

const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM";
const query = `code_challenge=${challenge}&code_challenge_method=S256&redirect_uri=${encodeURIComponent("opengent://auth/callback")}&state=st-1`;

test.describe("desktop sign-in", () => {
  test("signs in first, then issues a one-time code for the desktop app", async ({ page }) => {
    const state = await mockApi(page, { persona: "member", loggedIn: false });
    // 自定义协议的跳转在测试浏览器中会失败，拦截后只检查目标地址。
    await page.route("opengent://**", (route) => route.abort());
    await page.goto(`./native-login?${query}`);
    await expect(page).toHaveURL(/\/login\?redirect=/);
    await page.locator("#login-email").fill("alice@example.com");
    await page.locator("#login-password").fill(PASSWORD);
    await page.getByRole("button", { name: "登录", exact: true }).click();

    await expect
      .poll(() => state.writes.find((w) => w.key === "POST /auth/native/authorizations")?.body)
      .toEqual({
        code_challenge: challenge,
        code_challenge_method: "S256",
        redirect_uri: "opengent://auth/callback",
        state: "st-1",
      });
    await expect(page.getByRole("link", { name: /返回客户端/ })).toHaveAttribute(
      "href",
      "opengent://auth/callback?code=ogn_test&state=st-1",
    );
    // 只签发一次。
    expect(state.writes.filter((w) => w.key === "POST /auth/native/authorizations")).toHaveLength(
      1,
    );
  });
});
