import { describe, expect, it } from "vite-plus/test";

import { ssoErrorMessageKey } from "~/features/auth/ssoError";

describe("ssoErrorMessageKey", () => {
  it.each([
    ["verification_required", "login.sso_verification_required"],
    ["wecom_open_in_app", "login.sso_wecom_open_in_app"],
    ["email_missing", "login.sso_email_missing"],
    ["<script>", "login.sso_failed"],
  ])("%s", (reason, want) => {
    expect(ssoErrorMessageKey(reason)).toBe(want);
  });
});
