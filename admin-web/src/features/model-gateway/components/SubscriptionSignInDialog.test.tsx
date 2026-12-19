import { OpenGentApiError } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayDeviceSignin, GatewayProvider } from "~/features/model-gateway/api";
import { SubscriptionSignInDialog } from "~/features/model-gateway/components/SubscriptionSignInDialog";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

const CHATGPT_PROVIDER: GatewayProvider = {
  id: "mgw_chatgpt",
  plugin_key: "opengent",
  conversion: "opengent",
  provider_kind: "native",
  plugin_version: "",
  name: "ChatGPT 订阅",
  upstream_provider: "chatgpt",
  upstream_base_url: "",
  backend_version: "",
  inference_base_url: "",
  inference_key_last4: "",
  management_base_url: "",
  management_key_last4: "",
  external_scope_ref: "",
  management_scope: "none",
  management_identity: "",
  management_result: "",
  status: "active",
  allowed_project_ids: [],
  model_sync: "off",
  fetch_models: true,
  auto_disable_missing: false,
  disable_on_empty_list: false,
  notify_email: false,
  created_at: "2026-12-13T08:00:00Z",
  updated_at: "2026-12-13T08:00:00Z",
};

const COPILOT_PROVIDER: GatewayProvider = {
  ...CHATGPT_PROVIDER,
  id: "mgw_copilot",
  name: "GitHub Copilot",
  upstream_provider: "copilot",
};

const WAITING_DEVICE: GatewayDeviceSignin = {
  id: "mgs_1",
  provider_id: CHATGPT_PROVIDER.id,
  upstream_provider: "chatgpt",
  flow_kind: "device_code",
  status: "waiting",
  user_code: "ABCD-1234",
  verification_uri: "https://auth.openai.com/codex/device",
  poll_interval_seconds: 2,
  expires_at: "2099-12-13T12:15:00Z",
  created_at: "2026-12-13T12:00:00Z",
  updated_at: "2026-12-13T12:00:00Z",
};

describe("SubscriptionSignInDialog", () => {
  it("defaults ChatGPT to oauth_pkce, requires ToS acknowledgement, and completes via callback URL", async () => {
    const user = userEvent.setup();
    const pkceWaiting: GatewayDeviceSignin = {
      ...WAITING_DEVICE,
      id: "mgs_pkce_default",
      flow_kind: "oauth_pkce",
      user_code: "",
      authorize_url: "https://auth.openai.com/oauth/authorize?state=st_default",
    };
    const startSpy = vi.spyOn(api.modelGateway, "startDeviceSignin").mockResolvedValue(pkceWaiting);
    const completeSpy = vi
      .spyOn(api.modelGateway, "completeDeviceSigninCallback")
      .mockResolvedValue({
        ...pkceWaiting,
        status: "completed",
        authorize_url: "",
        account_id: "mga_sub_1",
      });
    const onOpenChange = vi.fn();
    const onCompleted = vi.fn();

    renderWithQueryClient(
      <SubscriptionSignInDialog
        tenant="acme"
        provider={CHATGPT_PROVIDER}
        open
        onOpenChange={onOpenChange}
        onCompleted={onCompleted}
      />,
    );

    const dialog = within(await screen.findByRole("dialog"));
    const startBtn = dialog.getByRole("button", { name: "发起登录" });
    expect(startBtn).toBeDisabled();

    await user.click(dialog.getByRole("checkbox"));
    expect(startBtn).toBeEnabled();
    await user.click(startBtn);

    await waitFor(() =>
      expect(startSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          path: { provider: CHATGPT_PROVIDER.id },
          body: expect.objectContaining({
            flow_kind: "oauth_pkce",
            tos_accepted: true,
          }),
        }),
      ),
    );
    expect(await dialog.findByTestId("pkce-callback-waiting")).toBeVisible();
    await user.type(
      dialog.getByLabelText("回调 URL"),
      "http://localhost:1455/auth/callback?code=ac_default&state=st_default",
    );
    await user.click(dialog.getByRole("button", { name: "完成登录" }));

    await waitFor(() =>
      expect(completeSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          path: { signin: "mgs_pkce_default" },
          body: {
            callback_url: "http://localhost:1455/auth/callback?code=ac_default&state=st_default",
          },
        }),
      ),
    );
    await waitFor(() => expect(onCompleted).toHaveBeenCalledTimes(1));
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("allows switching ChatGPT to device_code and auto-falls back to oauth_pkce on DEVICE_SIGNIN_UNAVAILABLE", async () => {
    const user = userEvent.setup();
    const pkceWaiting: GatewayDeviceSignin = {
      ...WAITING_DEVICE,
      id: "mgs_pkce",
      flow_kind: "oauth_pkce",
      user_code: "",
      authorize_url: "https://auth.openai.com/oauth/authorize?state=st_1",
    };
    const startSpy = vi
      .spyOn(api.modelGateway, "startDeviceSignin")
      .mockRejectedValueOnce(new OpenGentApiError(503, "DEVICE_SIGNIN_UNAVAILABLE", "unavailable"))
      .mockResolvedValueOnce(pkceWaiting);
    const completeSpy = vi
      .spyOn(api.modelGateway, "completeDeviceSigninCallback")
      .mockResolvedValue({
        ...pkceWaiting,
        status: "completed",
        authorize_url: "",
        account_id: "mga_pkce_1",
      });
    const onCompleted = vi.fn();

    renderWithQueryClient(
      <SubscriptionSignInDialog
        tenant="acme"
        provider={CHATGPT_PROVIDER}
        open
        onOpenChange={vi.fn()}
        onCompleted={onCompleted}
      />,
    );

    const dialog = within(await screen.findByRole("dialog"));
    await user.click(
      dialog.getByRole("button", {
        name: i18n.t("modelGateway:accounts.signInDialog.flowDeviceCode"),
      }),
    );
    await user.click(dialog.getByRole("checkbox"));
    await user.click(dialog.getByRole("button", { name: "发起登录" }));

    expect(await dialog.findByTestId("device-fallback-notice")).toBeVisible();
    expect(await dialog.findByTestId("pkce-callback-waiting")).toBeVisible();
    expect(startSpy).toHaveBeenCalledTimes(2);
    expect(startSpy).toHaveBeenNthCalledWith(
      1,
      expect.objectContaining({
        body: expect.objectContaining({ flow_kind: "device_code", tos_accepted: true }),
      }),
    );
    expect(startSpy).toHaveBeenNthCalledWith(
      2,
      expect.objectContaining({
        body: expect.objectContaining({ flow_kind: "oauth_pkce", tos_accepted: true }),
      }),
    );

    await user.type(
      dialog.getByLabelText("回调 URL"),
      "http://localhost:1455/auth/callback?code=ac_1&state=st_1",
    );
    await user.click(dialog.getByRole("button", { name: "完成登录" }));

    await waitFor(() =>
      expect(completeSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          path: { signin: "mgs_pkce" },
          body: { callback_url: "http://localhost:1455/auth/callback?code=ac_1&state=st_1" },
        }),
      ),
    );
    await waitFor(() => expect(onCompleted).toHaveBeenCalledTimes(1));
  });

  it("validates Copilot GitHub Enterprise Cloud host before starting", async () => {
    const user = userEvent.setup();
    const startSpy = vi.spyOn(api.modelGateway, "startDeviceSignin").mockResolvedValue({
      ...WAITING_DEVICE,
      upstream_provider: "copilot",
      verification_uri: "https://acme.ghe.com/login/device",
    });

    renderWithQueryClient(
      <SubscriptionSignInDialog
        tenant="acme"
        provider={COPILOT_PROVIDER}
        open
        onOpenChange={vi.fn()}
      />,
    );

    const dialog = within(await screen.findByRole("dialog"));
    await user.click(dialog.getByRole("checkbox"));
    const hostInput = dialog.getByLabelText("GitHub Enterprise Cloud 域名（可选）");
    await user.type(hostInput, "https://evil.example.com");
    expect(dialog.getByRole("button", { name: "发起登录" })).toBeDisabled();
    expect(dialog.getByText("仅允许合法的 *.ghe.com 企业子域名（不含协议与路径）。")).toBeVisible();

    await user.clear(hostInput);
    await user.type(hostInput, "acme.ghe.com");
    expect(dialog.getByRole("button", { name: "发起登录" })).toBeEnabled();
    await user.click(dialog.getByRole("button", { name: "发起登录" }));

    await waitFor(() =>
      expect(startSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          body: expect.objectContaining({
            enterprise_host: "acme.ghe.com",
            tos_accepted: true,
          }),
        }),
      ),
    );
  });

  it("exits the waiting screen immediately when Cancel session succeeds after pollQuery cached waiting", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "startDeviceSignin").mockResolvedValue(WAITING_DEVICE);
    vi.spyOn(api.modelGateway, "getDeviceSignin").mockResolvedValue(WAITING_DEVICE);
    const cancelSpy = vi.spyOn(api.modelGateway, "cancelDeviceSignin").mockResolvedValue({
      ...WAITING_DEVICE,
      status: "cancelled",
    });

    renderWithQueryClient(
      <SubscriptionSignInDialog
        tenant="acme"
        provider={CHATGPT_PROVIDER}
        open
        onOpenChange={vi.fn()}
      />,
    );

    const dialog = within(await screen.findByRole("dialog"));
    await user.click(
      dialog.getByRole("button", {
        name: i18n.t("modelGateway:accounts.signInDialog.flowDeviceCode"),
      }),
    );
    await user.click(dialog.getByRole("checkbox"));
    await user.click(dialog.getByRole("button", { name: "发起登录" }));

    expect(await dialog.findByTestId("device-code-waiting")).toBeVisible();
    await waitFor(() => expect(api.modelGateway.getDeviceSignin).toHaveBeenCalled());

    await user.click(
      dialog.getByRole("button", {
        name: i18n.t("modelGateway:accounts.signInDialog.cancelSession"),
      }),
    );
    await waitFor(() => expect(cancelSpy).toHaveBeenCalledTimes(1));

    await waitFor(() =>
      expect(dialog.queryByTestId("device-code-waiting")).not.toBeInTheDocument(),
    );
    expect(
      dialog.getByRole("button", { name: i18n.t("modelGateway:accounts.signInDialog.retry") }),
    ).toBeVisible();
  });

  it("ignores a late in-flight waiting poll resolving after Cancel session succeeds", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "startDeviceSignin").mockResolvedValue(WAITING_DEVICE);
    let resolvePoll!: (v: GatewayDeviceSignin) => void;
    vi.spyOn(api.modelGateway, "getDeviceSignin").mockImplementation(
      () =>
        new Promise<GatewayDeviceSignin>((resolve) => {
          resolvePoll = resolve;
        }),
    );
    const cancelSpy = vi.spyOn(api.modelGateway, "cancelDeviceSignin").mockResolvedValue({
      ...WAITING_DEVICE,
      status: "cancelled",
    });

    renderWithQueryClient(
      <SubscriptionSignInDialog
        tenant="acme"
        provider={CHATGPT_PROVIDER}
        open
        onOpenChange={vi.fn()}
      />,
    );

    const dialog = within(await screen.findByRole("dialog"));
    await user.click(
      dialog.getByRole("button", {
        name: i18n.t("modelGateway:accounts.signInDialog.flowDeviceCode"),
      }),
    );
    await user.click(dialog.getByRole("checkbox"));
    await user.click(dialog.getByRole("button", { name: "发起登录" }));

    expect(await dialog.findByTestId("device-code-waiting")).toBeVisible();
    await waitFor(() => expect(api.modelGateway.getDeviceSignin).toHaveBeenCalledTimes(1));

    await user.click(
      dialog.getByRole("button", {
        name: i18n.t("modelGateway:accounts.signInDialog.cancelSession"),
      }),
    );
    await waitFor(() => expect(cancelSpy).toHaveBeenCalledTimes(1));

    resolvePoll(WAITING_DEVICE);
    await waitFor(() =>
      expect(dialog.queryByTestId("device-code-waiting")).not.toBeInTheDocument(),
    );
    expect(
      dialog.getByRole("button", { name: i18n.t("modelGateway:accounts.signInDialog.retry") }),
    ).toBeVisible();
  });

  it("does not retry with oauth_pkce when oauth_pkce itself fails with DEVICE_SIGNIN_UNAVAILABLE", async () => {
    const user = userEvent.setup();
    const startSpy = vi
      .spyOn(api.modelGateway, "startDeviceSignin")
      .mockRejectedValueOnce(new OpenGentApiError(503, "DEVICE_SIGNIN_UNAVAILABLE", "unavailable"));

    renderWithQueryClient(
      <SubscriptionSignInDialog
        tenant="acme"
        provider={CHATGPT_PROVIDER}
        open
        onOpenChange={vi.fn()}
      />,
    );

    const dialog = within(await screen.findByRole("dialog"));
    await user.click(dialog.getByRole("checkbox"));
    await user.click(dialog.getByRole("button", { name: "发起登录" }));

    await waitFor(() => expect(startSpy).toHaveBeenCalledTimes(1));
    expect(dialog.queryByTestId("device-fallback-notice")).not.toBeInTheDocument();
  });

  it("renders poll errors when getDeviceSignin fails during device-code waiting", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "startDeviceSignin").mockResolvedValue(WAITING_DEVICE);
    vi.spyOn(api.modelGateway, "getDeviceSignin").mockRejectedValue(
      new OpenGentApiError(502, "UPSTREAM_UNAVAILABLE", "poll failed"),
    );

    renderWithQueryClient(
      <SubscriptionSignInDialog
        tenant="acme"
        provider={CHATGPT_PROVIDER}
        open
        onOpenChange={vi.fn()}
      />,
    );

    const dialog = within(await screen.findByRole("dialog"));
    await user.click(
      dialog.getByRole("button", {
        name: i18n.t("modelGateway:accounts.signInDialog.flowDeviceCode"),
      }),
    );
    await user.click(dialog.getByRole("checkbox"));
    await user.click(dialog.getByRole("button", { name: "发起登录" }));

    expect(await dialog.findByTestId("device-code-waiting")).toBeVisible();
    await waitFor(() => expect(document.querySelector("[data-api-error]")).toBeVisible());
  });
});
