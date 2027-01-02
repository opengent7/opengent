import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayProvider } from "~/features/model-gateway/api";
import { ProviderEditorSheet } from "~/features/model-gateway/components/ProviderEditorSheet";
import {
  CREATED_PROVIDER,
  setupProviderEditorSheet as setup,
} from "~/features/model-gateway/components/providerEditorSheetTestHelpers";
import { fillInput, renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

describe("ProviderEditorSheet unsaved draft guard", () => {
  it("closes an untouched editor right away once the catalog has loaded", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    const listCatalog = vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({
      items: [
        {
          id: "mce_1",
          provider_id: CREATED_PROVIDER.id,
          backend_model: "deepseek-v4.1-flash-1017",
          model_slug: "deepseek-v4.1-flash-1017",
          display_name: "",
          protocols: ["chat", "responses"],
          source: "manual",
          enabled: true,
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    } as never);
    const onClose = vi.fn();
    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={onClose} />,
    );
    await waitFor(() => expect(listCatalog).toHaveBeenCalled());
    expect((await screen.findAllByText(/deepseek-v4\.1-flash-1017/)).length).toBeGreaterThan(0);
    await user.click(screen.getByRole("button", { name: "关闭" }));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
  });

  it("asks before discarding edits and keeps the draft when the user backs out", async () => {
    const user = userEvent.setup();
    const { onClose } = setup(CREATED_PROVIDER);
    const nameInput = await screen.findByDisplayValue("基元律动");
    await fillInput(user, nameInput, " 2");
    await user.click(screen.getByRole("button", { name: "关闭" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByDisplayValue("基元律动 2")).toBeInTheDocument();

    await user.keyboard("{Escape}");
    await user.click(await screen.findByRole("button", { name: "放弃修改" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });

  it("confirms before switching a dirty native draft to an external connection", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGatewayPlugins, "list").mockResolvedValue({ items: [] });
    setup(null);
    await fillInput(user, await screen.findByLabelText("名称"), "My relay");
    await user.click(screen.getByRole("button", { name: "外部连接" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "放弃修改" }));
    expect(await screen.findByText("新增外部连接")).toBeInTheDocument();
  });

  it("allows editing Base URL, probing same-origin with saved credentials and cross-host without saved credentials, and saving directly", async () => {
    const user = userEvent.setup();
    const update = vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue({
      ...CREATED_PROVIDER,
      chat_base_url: "https://new-relay.example.com/v2",
    });
    const { detect, onSaved, onClose } = setup(CREATED_PROVIDER);

    const urlInput = await screen.findByLabelText("Base URL");
    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://tokenrhythm.studio/v1beta");

    await user.click(screen.getByRole("button", { name: "检测协议" }));
    await waitFor(() => expect(detect).toHaveBeenCalledTimes(1));
    expect(detect.mock.calls[0]![0].body).toEqual(
      expect.objectContaining({
        provider_id: CREATED_PROVIDER.id,
        chat_base_url: "https://tokenrhythm.studio/v1beta",
        api_key: undefined,
      }),
    );

    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://new-relay.example.com/v2");

    await user.click(screen.getByRole("button", { name: "检测协议" }));
    await waitFor(() => expect(detect).toHaveBeenCalledTimes(2));
    expect(detect.mock.calls[1]![0].body).toEqual(
      expect.objectContaining({
        provider_id: undefined,
        chat_base_url: "https://new-relay.example.com/v2",
        api_key: undefined,
      }),
    );

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update.mock.calls[0]![0]).toEqual({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: CREATED_PROVIDER.id },
      body: expect.objectContaining({
        chat_base_url: "https://new-relay.example.com/v2",
      }),
    });
    await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(1));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("allows editing upstream_provider on an existing native provider", async () => {
    const user = userEvent.setup();
    const update = vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue({
      ...CREATED_PROVIDER,
      upstream_provider: "openai",
    });
    setup(CREATED_PROVIDER);

    const upstreamSelect = await screen.findByRole("combobox", { name: "上游供应商" });
    await user.click(upstreamSelect);
    await user.click(await screen.findByRole("option", { name: "OpenAI" }));
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update.mock.calls[0]![0]).toEqual({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: CREATED_PROVIDER.id },
      body: expect.objectContaining({
        upstream_provider: "openai",
      }),
    });
  });

  it("cascades Base URL changes to filled Responses, Anthropic, Gemini, and Models URLs while leaving empty ones empty", async () => {
    const user = userEvent.setup();
    const fullProvider: GatewayProvider = {
      ...CREATED_PROVIDER,
      chat_base_url: "https://tokenrhythm.studio/v1",
      responses_base_url: "https://tokenrhythm.studio/v1",
      anthropic_base_url: "https://tokenrhythm.studio",
      gemini_base_url: "https://tokenrhythm.studio/v1beta",
      models_url: "https://tokenrhythm.studio/v1/models",
    };
    const update = vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue(fullProvider);
    setup(fullProvider);

    const urlInput = await screen.findByLabelText("Base URL");
    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://proxy.example.com/ai/v1");

    expect(screen.getByLabelText("Responses 地址")).toHaveValue("https://proxy.example.com/ai/v1");
    expect(screen.getByLabelText("Anthropic 地址")).toHaveValue("https://proxy.example.com/ai");
    expect(screen.getByLabelText("Gemini 地址")).toHaveValue("https://proxy.example.com/ai/v1beta");
    expect(screen.getByLabelText("模型列表地址")).toHaveValue(
      "https://proxy.example.com/ai/v1/models",
    );

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update.mock.calls[0]![0].body).toEqual(
      expect.objectContaining({
        chat_base_url: "https://proxy.example.com/ai/v1",
        responses_base_url: "https://proxy.example.com/ai/v1",
        anthropic_base_url: "https://proxy.example.com/ai",
        gemini_base_url: "https://proxy.example.com/ai/v1beta",
        models_url: "https://proxy.example.com/ai/v1/models",
      }),
    );
  });

  it("does not populate empty endpoints on Base URL change and does not cascade when editing a secondary endpoint", async () => {
    const user = userEvent.setup();
    const partialProvider: GatewayProvider = {
      ...CREATED_PROVIDER,
      chat_base_url: "https://tokenrhythm.studio/v1",
      responses_base_url: "https://tokenrhythm.studio/v1",
      anthropic_base_url: "https://tokenrhythm.studio",
      gemini_base_url: "",
      models_url: "",
    };
    setup(partialProvider);

    const urlInput = await screen.findByLabelText("Base URL");
    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://relay-a.example.com/v1");

    expect(screen.getByLabelText("Responses 地址")).toHaveValue("https://relay-a.example.com/v1");
    expect(screen.getByLabelText("Anthropic 地址")).toHaveValue("https://relay-a.example.com");
    expect(screen.getByLabelText("Gemini 地址")).toHaveValue("");
    expect(screen.getByLabelText("模型列表地址")).toHaveValue("");

    const anthInput = screen.getByLabelText("Anthropic 地址");
    await user.clear(anthInput);
    await fillInput(user, anthInput, "https://relay-a.example.com/anthropic");
    expect(urlInput).toHaveValue("https://relay-a.example.com/v1");

    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://relay-b.example.com/v1");
    expect(screen.getByLabelText("Responses 地址")).toHaveValue("https://relay-b.example.com/v1");
    expect(screen.getByLabelText("Anthropic 地址")).toHaveValue(
      "https://relay-b.example.com/anthropic",
    );
    expect(screen.getByLabelText("Gemini 地址")).toHaveValue("");
    expect(screen.getByLabelText("模型列表地址")).toHaveValue("");
  });

  it("D-150: keeps same-origin /v1beta edits frictionless, and reuses inline account key inputs for probing and saving on cross-host edits", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({
      items: [
        {
          id: "mga_primary",
          provider_id: CREATED_PROVIDER.id,
          external_account_ref: "",
          account_label: "Prod Primary Key",
          auth_kind: "api_key",
          credential_last4: "09DI",
          status: "active",
          limits: {},
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    const detect = vi.spyOn(api.modelGateway, "detectProtocols").mockResolvedValue({
      results: [{ protocol: "chat", base_url: "https://new-relay.example.com/v1", ok: true }],
      checked_at: "2026-12-17T08:00:00Z",
    });
    const update = vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue({
      ...CREATED_PROVIDER,
      chat_base_url: "https://new-relay.example.com/v1",
    });

    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={vi.fn()} />,
    );
    expect(await screen.findByText("Prod Primary Key")).toBeVisible();

    const urlInput = screen.getByLabelText("Base URL");
    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://tokenrhythm.studio/v1beta");
    expect(screen.queryByPlaceholderText(/输入新 API Key.*09DI/)).toBeNull();

    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://new-relay.example.com/v1");
    const inlineKeyInput = await screen.findByPlaceholderText(/输入新 API Key.*09DI/);
    expect(inlineKeyInput).toBeVisible();

    await user.click(screen.getByRole("button", { name: "检测协议" }));
    await waitFor(() => expect(detect).toHaveBeenCalledTimes(1));
    expect(detect.mock.calls[0]![0].body.provider_id).toBeUndefined();
    expect(detect.mock.calls[0]![0].body.api_key).toBeUndefined();

    await fillInput(user, inlineKeyInput, "sk-rebound-new-9999");
    await user.click(screen.getByRole("button", { name: "检测协议" }));
    await waitFor(() => expect(detect).toHaveBeenCalledTimes(2));
    expect(detect.mock.calls[1]![0].body.provider_id).toBeUndefined();
    expect(detect.mock.calls[1]![0].body.api_key).toBe("sk-rebound-new-9999");

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update.mock.calls[0]![0].body).toEqual(
      expect.objectContaining({
        chat_base_url: "https://new-relay.example.com/v1",
        account_keys: [{ account_id: "mga_primary", api_key: "sk-rebound-new-9999" }],
      }),
    );
    expect(update.mock.calls[0]![0].body.discard_credentials).toBeUndefined();
  });

  it("D-150: clears hidden rebind keys when reverting cross-host URL back to original destination", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({
      items: [
        {
          id: "mga_primary",
          provider_id: CREATED_PROVIDER.id,
          external_account_ref: "",
          account_label: "Prod Primary Key",
          auth_kind: "api_key",
          credential_last4: "09DI",
          status: "active",
          limits: {},
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    const update = vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue(CREATED_PROVIDER);

    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={vi.fn()} />,
    );
    expect(await screen.findByText("Prod Primary Key")).toBeVisible();

    const urlInput = screen.getByLabelText("Base URL");
    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://other-relay.example.com/v1");
    const inlineKeyInput = await screen.findByPlaceholderText(/输入新 API Key.*09DI/);

    await fillInput(user, inlineKeyInput, "sk-stale-rebind-1234");

    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://tokenrhythm.studio/v1");
    await waitFor(() => expect(screen.queryByPlaceholderText(/输入新 API Key.*09DI/)).toBeNull());

    const nameInput = screen.getByLabelText("名称");
    await user.clear(nameInput);
    await fillInput(user, nameInput, "TokenRhythm Renamed");
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update.mock.calls[0]![0].body.account_keys).toBeUndefined();
    expect(update.mock.calls[0]![0].body.discard_credentials).toBeUndefined();
  });

  it("D-150: automatically sends discard_credentials when cross-host saving with blank or OAuth accounts", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({
      items: [
        {
          id: "mga_oauth",
          provider_id: CREATED_PROVIDER.id,
          external_account_ref: "",
          account_label: "OAuth Account",
          auth_kind: "oauth_subscription",
          credential_last4: "ABCD",
          status: "active",
          limits: {},
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    const update = vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue({
      ...CREATED_PROVIDER,
      chat_base_url: "https://oauth-new.example.com/v1",
    });

    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={vi.fn()} />,
    );
    expect(await screen.findByText("OAuth Account")).toBeVisible();

    const urlInput = screen.getByLabelText("Base URL");
    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://oauth-new.example.com/v1");
    expect(await screen.findByText("保存时清除旧凭据并停用")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update.mock.calls[0]![0].body.discard_credentials).toBe(true);
  });

  it("D-150: allows 1-click cross-host save with blank API key (discarding old credential) and creating an extra key", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({
      items: [
        {
          id: "mga_primary",
          provider_id: CREATED_PROVIDER.id,
          external_account_ref: "",
          account_label: "Key 1",
          auth_kind: "api_key",
          credential_last4: "09DI",
          status: "active",
          limits: {},
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    const update = vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue({
      ...CREATED_PROVIDER,
      chat_base_url: "http://163.61.30.153:18000",
    });
    const createAccount = vi.spyOn(api.modelGateway, "createAccount").mockResolvedValue({
      id: "mga_extra",
      provider_id: CREATED_PROVIDER.id,
      external_account_ref: "",
      account_label: "Key 2",
      auth_kind: "api_key",
      credential_last4: "8888",
      status: "active",
      limits: {},
      created_at: "2026-12-17T08:00:00Z",
      updated_at: "2026-12-17T08:00:00Z",
    });

    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={vi.fn()} />,
    );
    expect(await screen.findByText("Key 1")).toBeVisible();

    const urlInput = screen.getByLabelText("Base URL");
    await user.clear(urlInput);
    await fillInput(user, urlInput, "http://163.61.30.153:18000");
    expect(await screen.findByPlaceholderText(/输入新 API Key.*09DI/)).toBeVisible();

    await user.click(screen.getByRole("button", { name: "添加另一个密钥" }));
    await fillInput(user, screen.getByLabelText("API Key 1"), "sk-extra-key-8888");
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update.mock.calls[0]![0].body.account_keys).toBeUndefined();
    expect(update.mock.calls[0]![0].body.discard_credentials).toBe(true);
    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(1));
    expect(createAccount.mock.calls[0]![0].body).toEqual(
      expect.objectContaining({
        account_label: "Key 2",
        api_key: "sk-extra-key-8888",
      }),
    );
  });

  it("defaults auto-publish route groups OFF when tenant Auto-Groups is enabled, with an explanatory note, and still allows explicit opt-in", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_1",
      slug: "acme",
      name: "Acme",
      status: "active",
      plan: "pro",
      security_policy: {
        min_sandbox_level: "standard",
        allow_member_capabilities: true,
        allow_model_virtual_keys: true,
        model_gateway_auto_groups: true,
        model_gateway_auto_group_min_providers: 20,
      },
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "createProvider").mockResolvedValue(CREATED_PROVIDER);
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [
        {
          id: "mrg_qwen",
          name: "qwen4-35b-a3b",
          model_slug: "qwen4-35b-a3b",
          description: "",
          strategy: "order",
          status: "published",
          managed_mode: "manual",
          draft_version: 2,
          published_revision_id: "mrr_1",
          has_unpublished_changes: false,
          members: [
            {
              id: "mrm_colab",
              provider_id: "mgw_colab",
              backend_model: "qwen4-35b-a3b",
              backend_route_ref: "",
              protocol: "chat",
              priority: 0,
              weight: 1,
              enabled: true,
            },
          ],
          allowed_project_ids: [],
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    const createGroup = vi.spyOn(api.modelRouteGroups, "create").mockResolvedValue({
      id: "mrg_glm",
      name: "glm-5.3-flash",
      model_slug: "glm-5.3-flash",
      description: "",
      strategy: "order",
      status: "published",
      draft_version: 2,
      members: [],
      allowed_project_ids: [],
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });
    const updateGroup = vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue({
      id: "mrg_qwen",
      name: "qwen4-35b-a3b",
      model_slug: "qwen4-35b-a3b",
      description: "",
      strategy: "order",
      status: "published",
      draft_version: 3,
      members: [],
      allowed_project_ids: [],
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });

    renderWithQueryClient(
      <ProviderEditorSheet
        tenant="acme"
        initial={null}
        defaultAutoPublishRoutes
        onClose={vi.fn()}
      />,
    );

    await fillInput(user, screen.getByLabelText("名称"), "adaptionlabs");
    await fillInput(user, screen.getByLabelText("Base URL"), "https://api.example.com/v1");
    await fillInput(user, screen.getByLabelText("API Key 1"), "sk-test-key-1234");
    const modelInput = screen.getByPlaceholderText("添加模型 ID...");
    await user.type(modelInput, "qwen4-35b-a3b{Enter}");
    await user.type(modelInput, "glm-5.3-flash{Enter}");

    const checkbox = screen.getByRole("checkbox", {
      name: "为所选模型创建或更新同名路由组，并在保存后立即发布",
    });
    await waitFor(() => expect(checkbox).not.toBeChecked());
    expect(screen.getByTestId("auto-groups-publish-note")).toBeVisible();

    await user.click(checkbox);
    expect(checkbox).toBeChecked();

    await user.click(screen.getByRole("button", { name: "添加" }));

    await waitFor(() => expect(createGroup).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(updateGroup).toHaveBeenCalledTimes(1));
    expect(createGroup.mock.calls[0]![0].body).toMatchObject({
      model_slug: "glm-5.3-flash",
      publish: true,
      members: [expect.objectContaining({ provider_id: CREATED_PROVIDER.id })],
    });
    expect(updateGroup.mock.calls[0]![0].path).toEqual({ route_group: "mrg_qwen" });
    expect(updateGroup.mock.calls[0]![0].body.members).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ provider_id: "mgw_colab", backend_model: "qwen4-35b-a3b" }),
        expect.objectContaining({
          provider_id: CREATED_PROVIDER.id,
          backend_model: "qwen4-35b-a3b",
        }),
      ]),
    );
  });

  it("auto-publishes new and existing selected models into route groups when editing a provider", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({
      items: [
        {
          id: "mce_qwen",
          provider_id: CREATED_PROVIDER.id,
          backend_model: "qwen4-35b-a3b",
          backend_route_ref: "",
          model_slug: "qwen4-35b-a3b",
          display_name: "Qwen4 35B",
          protocols: ["chat"],
          source: "manual",
          enabled: true,
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue(CREATED_PROVIDER);
    const createCatalog = vi.spyOn(api.modelGateway, "createModelCatalogEntry").mockResolvedValue({
      id: "mce_glm",
      provider_id: CREATED_PROVIDER.id,
      backend_model: "glm-5.2",
      backend_route_ref: "",
      model_slug: "glm-5.2",
      display_name: "",
      protocols: ["chat"],
      source: "manual",
      enabled: true,
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [
        {
          id: "mrg_qwen",
          name: "qwen4-35b-a3b",
          model_slug: "qwen4-35b-a3b",
          description: "",
          strategy: "order",
          status: "published",
          managed_mode: "manual",
          draft_version: 4,
          published_revision_id: "mrr_4",
          has_unpublished_changes: false,
          members: [
            {
              id: "mrm_colab",
              provider_id: "mgw_colab",
              backend_model: "qwen4-35b-a3b",
              backend_route_ref: "",
              protocol: "chat",
              priority: 0,
              weight: 1,
              enabled: true,
            },
          ],
          allowed_project_ids: [],
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    const createGroup = vi.spyOn(api.modelRouteGroups, "create").mockResolvedValue({
      id: "mrg_glm",
      name: "glm-5.2",
      model_slug: "glm-5.2",
      description: "",
      strategy: "order",
      status: "published",
      draft_version: 2,
      members: [],
      allowed_project_ids: [],
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });
    const updateGroup = vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue({
      id: "mrg_qwen",
      name: "qwen4-35b-a3b",
      model_slug: "qwen4-35b-a3b",
      description: "",
      strategy: "order",
      status: "published",
      draft_version: 5,
      members: [],
      allowed_project_ids: [],
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });

    renderWithQueryClient(
      <ProviderEditorSheet
        tenant="acme"
        initial={CREATED_PROVIDER}
        defaultAutoPublishRoutes
        onClose={vi.fn()}
      />,
    );

    expect(await screen.findByRole("button", { name: /qwen4-35b-a3b/ })).toBeVisible();
    await user.type(screen.getByPlaceholderText("添加模型 ID..."), "glm-5.2{Enter}");
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(createCatalog).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(createGroup).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(updateGroup).toHaveBeenCalledTimes(1));
    expect(createGroup.mock.calls[0]![0].body).toMatchObject({
      model_slug: "glm-5.2",
      publish: true,
    });
    expect(updateGroup.mock.calls[0]![0].path).toEqual({ route_group: "mrg_qwen" });
    expect(updateGroup.mock.calls[0]![0].body.members).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ provider_id: "mgw_colab" }),
        expect.objectContaining({ provider_id: CREATED_PROVIDER.id }),
      ]),
    );
  });

  it("skips route group auto-publish on edit when the checkbox is unchecked", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({
      items: [
        {
          id: "mce_qwen",
          provider_id: CREATED_PROVIDER.id,
          backend_model: "qwen4-35b-a3b",
          backend_route_ref: "",
          model_slug: "qwen4-35b-a3b",
          display_name: "Qwen4 35B",
          protocols: ["chat"],
          source: "manual",
          enabled: true,
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    const updateProvider = vi
      .spyOn(api.modelGateway, "updateProvider")
      .mockResolvedValue(CREATED_PROVIDER);
    const listGroups = vi.spyOn(api.modelRouteGroups, "list");

    renderWithQueryClient(
      <ProviderEditorSheet
        tenant="acme"
        initial={CREATED_PROVIDER}
        defaultAutoPublishRoutes
        onClose={vi.fn()}
      />,
    );

    expect(await screen.findByRole("button", { name: /qwen4-35b-a3b/ })).toBeVisible();
    const checkbox = screen.getByRole("checkbox", {
      name: "为所选模型创建或更新同名路由组，并在保存后立即发布",
    });
    await user.click(checkbox);
    expect(checkbox).not.toBeChecked();
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(updateProvider).toHaveBeenCalledTimes(1));
    expect(listGroups).not.toHaveBeenCalled();
  });

  it("saves model alias on create and publishes the alias route group mapped to backend_model", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    const createProvider = vi
      .spyOn(api.modelGateway, "createProvider")
      .mockResolvedValue(CREATED_PROVIDER);
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
    const createGroup = vi.spyOn(api.modelRouteGroups, "create").mockResolvedValue({
      id: "mrg_ds_flash",
      name: "deepseek-flash",
      model_slug: "deepseek-flash",
      description: "",
      strategy: "order",
      status: "published",
      draft_version: 2,
      members: [],
      allowed_project_ids: [],
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });

    renderWithQueryClient(
      <ProviderEditorSheet
        tenant="acme"
        initial={null}
        defaultAutoPublishRoutes
        onClose={vi.fn()}
      />,
    );

    await fillInput(user, screen.getByLabelText("名称"), "adaptionlabs");
    await fillInput(user, screen.getByLabelText("Base URL"), "https://api.example.com/v1");
    await fillInput(user, screen.getByLabelText("API Key 1"), "sk-test-key-1234");
    await user.type(
      screen.getByPlaceholderText("添加模型 ID..."),
      "deepseek-v4-1-flash-1017{Enter}",
    );

    await user.click(screen.getByRole("button", { name: "添加模型别名" }));
    await fillInput(
      user,
      screen.getByLabelText("deepseek-v4-1-flash-1017 的模型别名"),
      "deepseek-flash",
    );

    await user.click(screen.getByRole("button", { name: "添加" }));

    await waitFor(() => expect(createProvider).toHaveBeenCalledTimes(1));
    expect(createProvider.mock.calls[0]![0].body.models).toEqual([
      expect.objectContaining({
        backend_model: "deepseek-v4-1-flash-1017",
        model_slug: "deepseek-flash",
        enabled: true,
      }),
    ]);
    await waitFor(() => expect(createGroup).toHaveBeenCalledTimes(1));
    expect(createGroup.mock.calls[0]![0].body).toMatchObject({
      name: "deepseek-flash",
      model_slug: "deepseek-flash",
      publish: true,
      members: [
        expect.objectContaining({
          provider_id: CREATED_PROVIDER.id,
          backend_model: "deepseek-v4-1-flash-1017",
        }),
      ],
    });
  });

  it("updates model alias on edit and merges provider into existing alias route group", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({
      items: [
        {
          id: "mce_ds",
          provider_id: CREATED_PROVIDER.id,
          backend_model: "deepseek-v4-1-flash-1017",
          backend_route_ref: "",
          model_slug: "deepseek-v4-1-flash-1017",
          display_name: "DeepSeek V4.1 Flash",
          protocols: ["chat"],
          source: "manual",
          enabled: true,
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue(CREATED_PROVIDER);
    const updateCatalog = vi.spyOn(api.modelGateway, "updateModelCatalogEntry").mockResolvedValue({
      id: "mce_ds",
      provider_id: CREATED_PROVIDER.id,
      backend_model: "deepseek-v4-1-flash-1017",
      backend_route_ref: "",
      model_slug: "deepseek-flash",
      display_name: "DeepSeek V4.1 Flash",
      protocols: ["chat"],
      source: "manual",
      enabled: true,
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [
        {
          id: "mrg_ds_flash",
          name: "deepseek-flash",
          model_slug: "deepseek-flash",
          description: "",
          strategy: "order",
          status: "published",
          managed_mode: "manual",
          draft_version: 2,
          published_revision_id: "mrr_2",
          has_unpublished_changes: false,
          members: [
            {
              id: "mrm_other",
              provider_id: "mgw_other",
              backend_model: "ds-flash-v4",
              backend_route_ref: "",
              protocol: "chat",
              priority: 0,
              weight: 1,
              enabled: true,
            },
          ],
          allowed_project_ids: [],
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    const updateGroup = vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue({
      id: "mrg_ds_flash",
      name: "deepseek-flash",
      model_slug: "deepseek-flash",
      description: "",
      strategy: "order",
      status: "published",
      draft_version: 3,
      members: [],
      allowed_project_ids: [],
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });

    renderWithQueryClient(
      <ProviderEditorSheet
        tenant="acme"
        initial={CREATED_PROVIDER}
        defaultAutoPublishRoutes
        onClose={vi.fn()}
      />,
    );

    expect(await screen.findByRole("button", { name: /deepseek-v4-1-flash-1017/ })).toBeVisible();
    await user.click(screen.getByRole("button", { name: "添加模型别名" }));
    await fillInput(
      user,
      screen.getByLabelText("deepseek-v4-1-flash-1017 的模型别名"),
      "deepseek-flash",
    );
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(updateCatalog).toHaveBeenCalledTimes(1));
    expect(updateCatalog.mock.calls[0]![0].body).toMatchObject({
      enabled: true,
      model_slug: "deepseek-flash",
    });
    await waitFor(() => expect(updateGroup).toHaveBeenCalledTimes(1));
    expect(updateGroup.mock.calls[0]![0].path).toEqual({ route_group: "mrg_ds_flash" });
    expect(updateGroup.mock.calls[0]![0].body.members).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ provider_id: "mgw_other", backend_model: "ds-flash-v4" }),
        expect.objectContaining({
          provider_id: CREATED_PROVIDER.id,
          backend_model: "deepseek-v4-1-flash-1017",
        }),
      ]),
    );
  });

  it("renders authHeader as an OptionSelect, validates priceRate inline, and omits empty-list/email toggles in Advanced", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    const updateProvider = vi
      .spyOn(api.modelGateway, "updateProvider")
      .mockResolvedValue(CREATED_PROVIDER);

    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={vi.fn()} />,
    );

    await user.click(screen.getByRole("button", { name: "高级" }));
    const authSelect = await screen.findByRole("combobox", { name: "认证头" });
    await user.click(authSelect);
    await user.click(await screen.findByRole("option", { name: /x-api-key/ }));

    const priceInput = screen.getByLabelText("价格倍率");
    await user.clear(priceInput);
    await fillInput(user, priceInput, "200");
    expect(screen.getByText("价格倍率须在 0 到 100 之间")).toBeVisible();
    await user.clear(priceInput);
    await fillInput(user, priceInput, "1.5");
    expect(screen.queryByText("价格倍率须在 0 到 100 之间")).toBeNull();

    await user.click(screen.getByRole("switch", { name: "上游下线的模型自动停用" }));
    expect(screen.queryByRole("switch", { name: "上游列表为空时也停用" })).toBeNull();
    expect(screen.queryByRole("switch", { name: "自动停用时发送邮件" })).toBeNull();

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(updateProvider).toHaveBeenCalledTimes(1));
    const updateBody = updateProvider.mock.calls[0]![0].body as Record<string, unknown>;
    expect(updateBody).toEqual(
      expect.objectContaining({
        auth_header: "x-api-key",
        price_rate: 1.5,
        auto_disable_missing: true,
      }),
    );
    expect(updateBody.disable_on_empty_list).toBeUndefined();
    expect(updateBody.notify_email).toBeUndefined();
  });

  it("hides non-Google Vertex publishers when Express Mode is selected and exposes location presets", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });

    renderWithQueryClient(
      <ProviderEditorSheet
        tenant="acme"
        initial={{
          ...CREATED_PROVIDER,
          upstream_provider: "vertex",
          upstream_config: {
            gcp_auth_mode: "service_account",
            gcp_project_id: "my-proj",
            gcp_location: "us-east5",
            gcp_publisher: "anthropic",
          },
        }}
        onClose={vi.fn()}
      />,
    );

    expect(await screen.findByLabelText("GCP 区域")).toHaveAttribute("list", "mgw-gcp-locations");
    expect(screen.getByRole("button", { name: "Anthropic（Claude rawPredict）" })).toBeVisible();

    await user.click(screen.getByRole("button", { name: /Express Mode/ }));
    expect(screen.queryByRole("button", { name: "Anthropic（Claude rawPredict）" })).toBeNull();
    expect(screen.getByTestId("vertex-express-google-only")).toBeVisible();
  });
});
