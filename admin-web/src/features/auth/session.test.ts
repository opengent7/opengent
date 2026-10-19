import { beforeEach, describe, expect, it, vi } from "vite-plus/test";

const mocks = vi.hoisted(() => ({
  getOIDCVerificationInfo: vi.fn(),
  verifyOIDCEmail: vi.fn(),
  verifySignup: vi.fn(),
  setTokens: vi.fn(),
}));

vi.mock("~/api/client", () => ({
  api: {
    auth: {
      getOIDCVerificationInfo: mocks.getOIDCVerificationInfo,
      verifyOIDCEmail: mocks.verifyOIDCEmail,
      verifySignup: mocks.verifySignup,
    },
    session: {},
    setTokens: mocks.setTokens,
  },
}));

import { getOIDCVerificationInfo, verifyOIDCEmail, verifySignup } from "~/features/auth/session";

describe("OIDC verification session", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("previews the tenant without changing the session", async () => {
    mocks.getOIDCVerificationInfo.mockResolvedValue({ tenant_name: "Acme" });

    await expect(getOIDCVerificationInfo("ogv_preview")).resolves.toEqual({ tenantName: "Acme" });
    expect(mocks.getOIDCVerificationInfo).toHaveBeenCalledWith({ body: { token: "ogv_preview" } });
    expect(mocks.setTokens).not.toHaveBeenCalled();
  });

  it("keeps the server-validated return path after accepting the session", async () => {
    mocks.verifyOIDCEmail.mockResolvedValue({
      access_token: "access",
      must_change_password: false,
      return_to: "/admin/t/acme/projects",
    });

    await expect(verifyOIDCEmail("ogv_verify")).resolves.toEqual({
      mustChangePassword: false,
      returnTo: "/admin/t/acme/projects",
    });
    expect(mocks.setTokens).toHaveBeenCalledWith({ accessToken: "access" });
  });
});

describe("signup session", () => {
  beforeEach(() => vi.clearAllMocks());
  it("keeps only the access token in memory; the refresh token arrives as a cookie", async () => {
    mocks.verifySignup.mockResolvedValue({
      status: "approved",
      tenant_slug: "new",
      access_token: "at",
    });
    await verifySignup("ogs_test");
    expect(mocks.verifySignup).toHaveBeenCalledWith({ body: { token: "ogs_test" } });
    expect(mocks.setTokens).toHaveBeenCalledWith({ accessToken: "at" });
  });
  it("does not start a session while the request waits for approval", async () => {
    mocks.verifySignup.mockResolvedValue({ status: "pending_approval", tenant_slug: "new" });
    await expect(verifySignup("ogs_test")).resolves.toMatchObject({ status: "pending_approval" });
    expect(mocks.setTokens).not.toHaveBeenCalled();
  });
});
