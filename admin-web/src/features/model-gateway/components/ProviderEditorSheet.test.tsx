import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayProvider } from "~/features/model-gateway/api";
import { ProviderEditorSheet } from "~/features/model-gateway/components/ProviderEditorSheet";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

const CREATED_PROVIDER = makeGatewayProvider({
  id: "mgw_tr",
  name: "基元律动",
  upstream_provider: "openai_compatible",
  upstream_base_url: "https://tokenrhythm.studio/v1",
  base_api: "chat",
  chat_base_url: "https://tokenrhythm.studio/v1",
  responses_base_url: "https://tokenrhythm.studio/v1",
  anthropic_base_url: "https://tokenrhythm.studio",
  created_at: "2026-12-05T08:00:00Z",
  updated_at: "2026-12-05T08:00:00Z",
});

function setup(initial: GatewayProvider | null = null) {
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
  vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });

  const detect = vi.spyOn(api.modelGateway, "detectProtocols").mockResolvedValue({
    checked_at: "2026-12-05T08:00:00Z",
    results: [
      {
        protocol: "chat",
        base_url: "https://tokenrhythm.studio/v1",
        suggested_base_url: "https://tokenrhythm.studio/v1",
        ok: true,
        status_code: 200,
        latency_ms: 902,
        model: "deepseek-v4.1-flash-1017",
      },
      {
        protocol: "responses",
        base_url: "https://tokenrhythm.studio/v1",
        suggested_base_url: "https://tokenrhythm.studio/v1",
        ok: true,
        status_code: 200,
        latency_ms: 907,
        model: "GLM-5.3-Flash",
      },
      {
        protocol: "anthropic",
        base_url: "https://tokenrhythm.studio",
        suggested_base_url: "https://tokenrhythm.studio",
        ok: true,
        status_code: 200,
        latency_ms: 899,
        model: "deepseek-v4.1-flash-1017",
      },
    ],
  });

  const fetchUpstream = vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
    checked_at: "2026-12-05T08:00:00Z",
    items: [
      { id: "deepseek-v4.1-flash-1017", context_tokens: 1_000_000 },
      { id: "GLM-5.3-Flash", context_tokens: 1_000_000 },
    ],
    truncated: false,
  });

  const create = vi.spyOn(api.modelGateway, "createProvider").mockResolvedValue(CREATED_PROVIDER);
  const onClose = vi.fn();
  const onSaved = vi.fn();

  renderWithQueryClient(
    <ProviderEditorSheet tenant="acme" initial={initial} onClose={onClose} onSaved={onSaved} />,
  );
  return { detect, fetchUpstream, create, onClose, onSaved };
}

describe("ProviderEditorSheet", () => {
  it("detects protocols, applies URLs, fetches family-grouped models, and atomically creates provider", async () => {
    const user = userEvent.setup();
    const { detect, fetchUpstream, create, onSaved } = setup();

    await user.type(screen.getByLabelText("名称"), "基元律动");
    const urlInput = screen.getByLabelText("Base URL");
    await user.type(urlInput, "https://tokenrhythm.studio/v1");

    const keyInput = screen.getByLabelText("API Key 1");
    expect(keyInput).toHaveAttribute("type", "password");
    await user.type(keyInput, "sk-tr-secret-09DI");

    await user.click(screen.getByRole("button", { name: "检测协议" }));
    await waitFor(() => expect(detect).toHaveBeenCalledTimes(1));
    expect(await screen.findByTestId("protocol-probe-results")).toBeVisible();
    expect(screen.getByText("902 毫秒")).toBeVisible();
    expect(screen.getByText("GLM-5.3-Flash")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "使用检测结果" }));

    await user.click(screen.getByRole("button", { name: "获取模型列表" }));
    await waitFor(() => expect(fetchUpstream).toHaveBeenCalledTimes(1));
    const chip = await screen.findByRole("button", { name: /deepseek-v4\.1-flash-1017/i });
    await user.click(chip);
    expect(chip).toHaveAttribute("aria-pressed", "true");

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    const payload = create.mock.calls[0]![0].body;
    expect(payload).toMatchObject({
      plugin_key: "opengent",
      name: "基元律动",
      base_api: "chat",
      chat_base_url: "https://tokenrhythm.studio/v1",
      responses_base_url: "https://tokenrhythm.studio/v1",
      anthropic_base_url: "https://tokenrhythm.studio",
      fetch_models: true,
    });
    expect(payload.accounts).toHaveLength(1);
    expect(payload.accounts?.[0]?.api_key).toBe("sk-tr-secret-09DI");
    expect(payload.models).toEqual([
      expect.objectContaining({
        backend_model: "deepseek-v4.1-flash-1017",
        enabled: true,
      }),
    ]);
    expect(onSaved).toHaveBeenCalledWith(CREATED_PROVIDER);
  });

  it("respells Base URL when switching protocol tab before detection", async () => {
    const user = userEvent.setup();
    setup();

    const urlInput = screen.getByLabelText("Base URL");
    await user.type(urlInput, "https://tokenrhythm.studio/v1");
    await user.click(screen.getByRole("button", { name: "Anthropic 兼容" }));
    expect(urlInput).toHaveValue("https://tokenrhythm.studio");
  });

  it("preserves legacy upstream_base_url on rename-only edit without sending per-protocol URLs", async () => {
    const user = userEvent.setup();
    const legacyProvider: GatewayProvider = {
      ...CREATED_PROVIDER,
      id: "mgw_legacy",
      name: "Legacy Relay",
      base_api: undefined,
      chat_base_url: undefined,
      responses_base_url: undefined,
      anthropic_base_url: undefined,
      upstream_base_url: "https://legacy-relay.example.com/v1",
    };
    setup(legacyProvider);
    const update = vi
      .spyOn(api.modelGateway, "updateProvider")
      .mockResolvedValue({ ...legacyProvider, name: "Legacy Relay Renamed" });

    const nameInput = await screen.findByLabelText("名称");
    await waitFor(() => expect(api.modelGateway.listAccounts).toHaveBeenCalled());
    await user.click(nameInput);
    await user.clear(nameInput);
    await user.type(nameInput, "Legacy Relay Renamed");
    expect(nameInput).toHaveValue("Legacy Relay Renamed");
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    const body = update.mock.calls[0]![0].body;
    expect(body.name).toBe("Legacy Relay Renamed");
    expect(body.chat_base_url).toBeUndefined();
    expect(body.responses_base_url).toBeUndefined();
    expect(body.anthropic_base_url).toBeUndefined();
    expect(body.base_api).toBeUndefined();
  });

  it("requires confirmation showing account label and last4 before deleting an existing account", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({
      items: [
        {
          id: "mga_1",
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
    const del = vi.spyOn(api.modelGateway, "deleteAccount").mockResolvedValue(undefined);
    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={vi.fn()} />,
    );

    expect(await screen.findByText("Prod Primary Key")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "删除" }));
    expect(del).not.toHaveBeenCalled();
    expect(await screen.findByText(/Prod Primary Key.*09DI/)).toBeVisible();

    const confirmButtons = screen.getAllByRole("button", { name: "删除" });
    await user.click(confirmButtons[confirmButtons.length - 1]!);
    await waitFor(() => expect(del).toHaveBeenCalledTimes(1));
    expect(del.mock.calls[0]![0]).toEqual({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: CREATED_PROVIDER.id, account: "mga_1" },
    });
  });

  it("disables applying stale probe results after editing endpoints", async () => {
    const user = userEvent.setup();
    const { detect } = setup();

    const urlInput = screen.getByLabelText("Base URL");
    await user.type(urlInput, "https://tokenrhythm.studio/v1");
    await user.click(screen.getByRole("button", { name: "检测协议" }));
    await waitFor(() => expect(detect).toHaveBeenCalledTimes(1));

    const applyBtn = await screen.findByRole("button", { name: "使用检测结果" });
    expect(applyBtn).toBeEnabled();

    await user.type(urlInput, "/extra");
    expect(applyBtn).toBeDisabled();
    expect(screen.getByText(/请重新检测后再应用/)).toBeVisible();
  });

  it("reuses the same Idempotency-Key and label when manually retrying a failed bulk key addition", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    let calls = 0;
    const createAccount = vi
      .spyOn(api.modelGateway, "createAccount")
      .mockImplementation(async () => {
        calls += 1;
        if (calls === 2) {
          throw new Error("network lost");
        }
        return {
          id: `mga_${calls}`,
          provider_id: CREATED_PROVIDER.id,
          external_account_ref: "",
          account_label: "Key",
          auth_kind: "api_key",
          credential_last4: "0001",
          status: "active",
          limits: {},
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        };
      });
    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={vi.fn()} />,
    );

    await user.click(await screen.findByRole("button", { name: "添加另一个密钥" }));
    const keyInput = screen.getByPlaceholderText(/输入 API Key/);
    await user.type(keyInput, "sk-first-key-1111,sk-second-key-2222,sk-third-key-3333");
    await user.click(screen.getByRole("button", { name: "添加" }));

    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(3));
    expect((keyInput as HTMLInputElement).value).toBe("sk-second-key-2222");
    const firstAttemptForSecondKey = createAccount.mock.calls.find(
      ([req]) => req.body.api_key === "sk-second-key-2222",
    )![0] as {
      headers?: Record<string, string>;
      body: { account_label?: string; api_key?: string };
    };
    const thirdKey = createAccount.mock.calls.find(
      ([req]) => req.body.api_key === "sk-third-key-3333",
    )![0] as {
      headers?: Record<string, string>;
      body: { account_label?: string; api_key?: string };
    };
    expect(firstAttemptForSecondKey.headers?.["Idempotency-Key"]).toBeTruthy();
    expect(firstAttemptForSecondKey.body.account_label).toBe("Key 2");
    expect(thirdKey.body.account_label).toBe("Key 3");

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(4));
    const retrySecond = createAccount.mock.calls[3]![0] as {
      headers?: Record<string, string>;
      body: { account_label?: string; api_key?: string };
    };
    expect(retrySecond.headers?.["Idempotency-Key"]).toBe(
      firstAttemptForSecondKey.headers?.["Idempotency-Key"],
    );
    expect(retrySecond.body.account_label).toBe("Key 2");
    expect(retrySecond.body.api_key).toBe("sk-second-key-2222");
  });

  it("does not double-invalidate providers or models queries when saving provider edits", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue(CREATED_PROVIDER);
    vi.spyOn(api.modelGateway, "createModelCatalogEntry").mockResolvedValue({
      id: "mce_new",
      provider_id: CREATED_PROVIDER.id,
      backend_model: "gpt-5",
      backend_route_ref: "",
      model_slug: "gpt-5",
      display_name: "GPT-5",
      protocols: ["chat"],
      source: "manual",
      enabled: true,
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });

    const onClose = vi.fn();
    const { queryClient } = renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={onClose} />,
    );
    const invSpy = vi.spyOn(queryClient, "invalidateQueries");

    const manualInput = await screen.findByPlaceholderText("添加模型 ID...");
    await user.type(manualInput, "gpt-5");
    await user.keyboard("{Enter}");
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));

    const providersInv = invSpy.mock.calls.filter(
      ([filter]) =>
        JSON.stringify(filter?.queryKey) ===
        JSON.stringify(["tenant", "acme", "model-gateway", "providers"]),
    );
    const modelsInv = invSpy.mock.calls.filter(
      ([filter]) =>
        JSON.stringify(filter?.queryKey) ===
        JSON.stringify(["tenant", "acme", "model-gateway", "models", CREATED_PROVIDER.id]),
    );
    expect(providersInv).toHaveLength(1);
    expect(modelsInv).toHaveLength(1);
  });

  it("verifies and reconciles conflicting catalog entries on 409 CONFLICT and preserves desired protocols if PATCH fails", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    let listCalls = 0;
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockImplementation(async () => {
      listCalls += 1;
      if (listCalls === 1) return { items: [] };
      return {
        items: [
          {
            id: "mce_concurrent",
            provider_id: CREATED_PROVIDER.id,
            backend_model: "claude-sonnet-4-5",
            backend_route_ref: "",
            model_slug: "claude-sonnet-4-5",
            display_name: "Claude Sonnet 4.5",
            protocols: ["chat"],
            source: "manual",
            enabled: false,
            created_at: "2026-12-05T08:00:00Z",
            updated_at: "2026-12-05T08:00:00Z",
          },
        ],
      };
    });
    vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue(CREATED_PROVIDER);
    vi.spyOn(api.modelGateway, "createModelCatalogEntry").mockRejectedValue({ code: "CONFLICT" });
    let patchCalls = 0;
    const updateEntry = vi
      .spyOn(api.modelGateway, "updateModelCatalogEntry")
      .mockImplementation(async () => {
        patchCalls += 1;
        if (patchCalls === 1) {
          throw new Error("transient patch error");
        }
        return {
          id: "mce_concurrent",
          provider_id: CREATED_PROVIDER.id,
          backend_model: "claude-sonnet-4-5",
          backend_route_ref: "",
          model_slug: "claude-sonnet-4-5",
          display_name: "Claude Sonnet 4.5",
          protocols: ["anthropic"],
          source: "manual",
          enabled: true,
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        };
      });
    const onClose = vi.fn();
    const anthropicProvider = {
      ...CREATED_PROVIDER,
      base_api: "anthropic" as const,
      chat_base_url: "",
      responses_base_url: "",
      anthropic_base_url: "https://tokenrhythm.studio",
    };
    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={anthropicProvider} onClose={onClose} />,
    );

    const manualInput = await screen.findByPlaceholderText("添加模型 ID...");
    await user.type(manualInput, "claude-sonnet-4-5");
    await user.keyboard("{Enter}");
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(updateEntry).toHaveBeenCalledTimes(1));
    expect(updateEntry.mock.calls[0]![0]).toMatchObject({
      path: { provider: CREATED_PROVIDER.id, model: "mce_concurrent" },
      body: { enabled: true, protocols: ["anthropic"] },
    });
    expect(onClose).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(updateEntry).toHaveBeenCalledTimes(2));
    expect(updateEntry.mock.calls[1]![0]).toMatchObject({
      path: { provider: CREATED_PROVIDER.id, model: "mce_concurrent" },
      body: { enabled: true, protocols: ["anthropic"] },
    });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("skips occupied saved account labels when bulk adding keys after deleting an earlier key", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({
      items: [
        {
          id: "mga_existing_2",
          provider_id: CREATED_PROVIDER.id,
          external_account_ref: "",
          account_label: "Key 2",
          auth_kind: "api_key",
          credential_last4: "9999",
          status: "active",
          limits: {},
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    const createAccount = vi.spyOn(api.modelGateway, "createAccount").mockResolvedValue({
      id: "mga_new",
      provider_id: CREATED_PROVIDER.id,
      external_account_ref: "",
      account_label: "Key 3",
      auth_kind: "api_key",
      credential_last4: "1111",
      status: "active",
      limits: {},
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });
    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={vi.fn()} />,
    );

    expect(await screen.findByText("Key 2")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "添加另一个密钥" }));
    const keyInput = screen.getByPlaceholderText(/输入 API Key/);
    await user.type(keyInput, "sk-new-key-1111,sk-new-key-2222");
    await user.click(screen.getByRole("button", { name: "添加" }));

    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(2));
    expect(createAccount.mock.calls[0]![0].body.account_label).toBe("Key 3");
    expect(createAccount.mock.calls[1]![0].body.account_label).toBe("Key 4");
  });

  it("preserves existing draft key when pasting multiline keys at caret in create mode", async () => {
    const user = userEvent.setup();
    renderWithQueryClient(<ProviderEditorSheet tenant="acme" initial={null} onClose={vi.fn()} />);

    const key1 = screen.getByLabelText("API Key 1") as HTMLInputElement;
    await user.type(key1, "sk-existing-key-1111");
    key1.setSelectionRange(key1.value.length, key1.value.length);
    await user.paste("\nsk-pasted-key-2222\nsk-pasted-key-3333");

    await waitFor(() => expect(screen.getByLabelText("API Key 3")).toBeVisible());
    expect((screen.getByLabelText("API Key 1") as HTMLInputElement).value).toBe(
      "sk-existing-key-1111",
    );
    expect((screen.getByLabelText("API Key 2") as HTMLInputElement).value).toBe(
      "sk-pasted-key-2222",
    );
    expect((screen.getByLabelText("API Key 3") as HTMLInputElement).value).toBe(
      "sk-pasted-key-3333",
    );
  });

  it("retains the original Idempotency-Key across Idempotency-Key pending 409 retries", async () => {
    const user = userEvent.setup();
    let listCalls = 0;
    vi.spyOn(api.modelGateway, "listAccounts").mockImplementation(async () => {
      listCalls += 1;
      if (listCalls <= 1) return { items: [] };
      return {
        items: [
          {
            id: "mga_first",
            provider_id: CREATED_PROVIDER.id,
            external_account_ref: "",
            account_label: "Key 1",
            auth_kind: "api_key",
            credential_last4: "1111",
            status: "active",
            limits: {},
            created_at: "2026-12-05T08:00:00Z",
            updated_at: "2026-12-05T08:00:00Z",
          },
        ],
      };
    });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    let calls = 0;
    const createAccount = vi
      .spyOn(api.modelGateway, "createAccount")
      .mockImplementation(async () => {
        calls += 1;
        if (calls === 1) throw new Error("network lost");
        if (calls === 2) {
          throw {
            code: "CONFLICT",
            status: 409,
            details: { field: "Idempotency-Key", status: "pending" },
          };
        }
        return {
          id: "mga_first",
          provider_id: CREATED_PROVIDER.id,
          external_account_ref: "",
          account_label: "Key 1",
          auth_kind: "api_key",
          credential_last4: "1111",
          status: "active",
          limits: {},
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        };
      });
    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={vi.fn()} />,
    );

    await user.click(await screen.findByRole("button", { name: "添加另一个密钥" }));
    await user.type(screen.getByPlaceholderText(/输入 API Key/), "sk-idempotent-1111");
    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(1));

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(2));

    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(3));

    const k1 = (createAccount.mock.calls[0]![0] as { headers?: Record<string, string> }).headers?.[
      "Idempotency-Key"
    ];
    const k2 = (createAccount.mock.calls[1]![0] as { headers?: Record<string, string> }).headers?.[
      "Idempotency-Key"
    ];
    const k3 = (createAccount.mock.calls[2]![0] as { headers?: Record<string, string> }).headers?.[
      "Idempotency-Key"
    ];
    expect(k1).toBeTruthy();
    expect(k2).toBe(k1);
    expect(k3).toBe(k1);
    expect(createAccount.mock.calls[2]![0].body.account_label).toBe("Key 1");
  });

  it("keeps batch prefix numbering after a concurrent account_label 409 on the final remaining key", async () => {
    const user = userEvent.setup();
    const saved = [
      {
        id: "mga_team",
        provider_id: CREATED_PROVIDER.id,
        external_account_ref: "",
        account_label: "Team",
        auth_kind: "api_key" as const,
        credential_last4: "0000",
        status: "active" as const,
        limits: {},
        created_at: "2026-12-05T08:00:00Z",
        updated_at: "2026-12-05T08:00:00Z",
      },
    ];
    let concurrentCreated = false;
    vi.spyOn(api.modelGateway, "listAccounts").mockImplementation(async () => ({
      items: concurrentCreated
        ? [
            ...saved,
            { ...saved[0]!, id: "mga_t2", account_label: "Team 2" },
            { ...saved[0]!, id: "mga_t3", account_label: "Team 3" },
          ]
        : saved,
    }));
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    const createAccount = vi
      .spyOn(api.modelGateway, "createAccount")
      .mockImplementation(async (req) => {
        if (req.body.account_label === "Team 3") {
          concurrentCreated = true;
          throw {
            code: "CONFLICT",
            status: 409,
            details: { field: "account_label" },
          };
        }
        return {
          ...saved[0]!,
          id: `mga_${req.body.account_label}`,
          account_label: req.body.account_label ?? "",
        };
      });
    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={vi.fn()} />,
    );

    expect(await screen.findByText("Team")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "添加另一个密钥" }));
    await user.type(screen.getByPlaceholderText("账户名称（如 Key 1）"), "Team");
    await user.type(screen.getByPlaceholderText(/输入 API Key/), "sk-team-a-1111,sk-team-b-2222");
    await user.click(screen.getByRole("button", { name: "添加" }));

    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(2));
    expect(createAccount.mock.calls[0]![0].body.account_label).toBe("Team 2");
    expect(createAccount.mock.calls[1]![0].body.account_label).toBe("Team 3");

    expect(await screen.findByText("Team 3")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(3));
    expect(createAccount.mock.calls[2]![0].body.account_label).toBe("Team 4");
  });

  it("clears the credential draft when clicking Cancel so reopening cannot submit a stale key with a new Idempotency-Key", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    let calls = 0;
    const createAccount = vi
      .spyOn(api.modelGateway, "createAccount")
      .mockImplementation(async () => {
        calls += 1;
        if (calls === 2) throw new Error("network lost");
        return {
          id: `mga_${calls}`,
          provider_id: CREATED_PROVIDER.id,
          external_account_ref: "",
          account_label: `Key ${calls}`,
          auth_kind: "api_key",
          credential_last4: "0001",
          status: "active",
          limits: {},
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        };
      });
    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={vi.fn()} />,
    );

    await user.click(await screen.findByRole("button", { name: "添加另一个密钥" }));
    await user.type(
      screen.getByPlaceholderText(/输入 API Key/),
      "sk-first-key-1111,sk-second-key-2222",
    );
    await user.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(2));

    await user.click(screen.getByRole("button", { name: "取消" }));
    await user.click(screen.getByRole("button", { name: "添加另一个密钥" }));
    expect((screen.getByPlaceholderText(/输入 API Key/) as HTMLInputElement).value).toBe("");
    expect(screen.getByRole("button", { name: "添加" })).toBeDisabled();
  });

  it("disables inline Cancel and footer Close/Save while an inline bulk account creation is in flight", async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    let resolveFirst!: (val: unknown) => void;
    let calls = 0;
    vi.spyOn(api.modelGateway, "createAccount").mockImplementation(() => {
      calls += 1;
      if (calls === 1) {
        return new Promise<unknown>((res) => {
          resolveFirst = res;
        }) as ReturnType<typeof api.modelGateway.createAccount>;
      }
      return Promise.resolve({
        id: "mga_2",
        provider_id: CREATED_PROVIDER.id,
        external_account_ref: "",
        account_label: "Key 2",
        auth_kind: "api_key",
        credential_last4: "2222",
        status: "active",
        limits: {},
        created_at: "2026-12-05T08:00:00Z",
        updated_at: "2026-12-05T08:00:00Z",
      });
    });
    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={onClose} />,
    );

    await user.click(await screen.findByRole("button", { name: "添加另一个密钥" }));
    await user.type(
      screen.getByPlaceholderText(/输入 API Key/),
      "sk-first-key-1111,sk-second-key-2222",
    );
    await user.click(screen.getByRole("button", { name: "添加" }));

    await waitFor(() => expect(screen.getByRole("button", { name: "取消" })).toBeDisabled());
    expect(screen.getByRole("button", { name: "关闭" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
    expect(onClose).not.toHaveBeenCalled();
    resolveFirst({
      id: "mga_1",
      provider_id: CREATED_PROVIDER.id,
      external_account_ref: "",
      account_label: "Key 1",
      auth_kind: "api_key",
      credential_last4: "1111",
      status: "active",
      limits: {},
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "添加另一个密钥" })).toBeVisible(),
    );
  });

  it("disables inline Add while a provider save is pending so Save cannot unmount an in-flight batch", async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    const createAccount = vi.spyOn(api.modelGateway, "createAccount");
    let resolveSave!: (val: unknown) => void;
    vi.spyOn(api.modelGateway, "updateProvider").mockImplementation(
      () =>
        new Promise<unknown>((res) => {
          resolveSave = res;
        }) as ReturnType<typeof api.modelGateway.updateProvider>,
    );
    renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={onClose} />,
    );

    await user.click(await screen.findByRole("button", { name: "添加另一个密钥" }));
    await user.type(
      screen.getByPlaceholderText(/输入 API Key/),
      "sk-first-key-1111,sk-second-key-2222",
    );
    expect(screen.getByRole("button", { name: "添加" })).toBeEnabled();

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "添加" })).toBeDisabled());
    expect(screen.getByRole("button", { name: "取消" })).toBeDisabled();
    expect(createAccount).not.toHaveBeenCalled();

    resolveSave(CREATED_PROVIDER);
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
    expect(createAccount).not.toHaveBeenCalled();
  });
});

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
    await user.type(nameInput, " 2");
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
    await user.type(await screen.findByLabelText("名称"), "My relay");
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
    await user.type(urlInput, "https://tokenrhythm.studio/v1beta");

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
    await user.type(urlInput, "https://new-relay.example.com/v2");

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
    await user.type(urlInput, "https://proxy.example.com/ai/v1");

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
    await user.type(urlInput, "https://relay-a.example.com/v1");

    expect(screen.getByLabelText("Responses 地址")).toHaveValue("https://relay-a.example.com/v1");
    expect(screen.getByLabelText("Anthropic 地址")).toHaveValue("https://relay-a.example.com");
    expect(screen.getByLabelText("Gemini 地址")).toHaveValue("");
    expect(screen.getByLabelText("模型列表地址")).toHaveValue("");

    const anthInput = screen.getByLabelText("Anthropic 地址");
    await user.clear(anthInput);
    await user.type(anthInput, "https://relay-a.example.com/anthropic");
    expect(urlInput).toHaveValue("https://relay-a.example.com/v1");

    await user.clear(urlInput);
    await user.type(urlInput, "https://relay-b.example.com/v1");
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
    await user.type(urlInput, "https://tokenrhythm.studio/v1beta");
    expect(screen.queryByPlaceholderText(/输入新 API Key.*09DI/)).toBeNull();

    await user.clear(urlInput);
    await user.type(urlInput, "https://new-relay.example.com/v1");
    const inlineKeyInput = await screen.findByPlaceholderText(/输入新 API Key.*09DI/);
    expect(inlineKeyInput).toBeVisible();

    await user.click(screen.getByRole("button", { name: "检测协议" }));
    await waitFor(() => expect(detect).toHaveBeenCalledTimes(1));
    expect(detect.mock.calls[0]![0].body.provider_id).toBeUndefined();
    expect(detect.mock.calls[0]![0].body.api_key).toBeUndefined();

    await user.type(inlineKeyInput, "sk-rebound-new-9999");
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
    await user.type(urlInput, "https://other-relay.example.com/v1");
    const inlineKeyInput = await screen.findByPlaceholderText(/输入新 API Key.*09DI/);

    await user.type(inlineKeyInput, "sk-stale-rebind-1234");

    await user.clear(urlInput);
    await user.type(urlInput, "https://tokenrhythm.studio/v1");
    await waitFor(() => expect(screen.queryByPlaceholderText(/输入新 API Key.*09DI/)).toBeNull());

    const nameInput = screen.getByLabelText("名称");
    await user.clear(nameInput);
    await user.type(nameInput, "TokenRhythm Renamed");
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
    await user.type(urlInput, "https://oauth-new.example.com/v1");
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
    await user.type(urlInput, "http://163.61.30.153:18000");
    expect(await screen.findByPlaceholderText(/输入新 API Key.*09DI/)).toBeVisible();

    await user.click(screen.getByRole("button", { name: "添加另一个密钥" }));
    await user.type(screen.getByLabelText("API Key 1"), "sk-extra-key-8888");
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

    await user.type(screen.getByLabelText("名称"), "adaptionlabs");
    await user.type(screen.getByLabelText("Base URL"), "https://api.example.com/v1");
    await user.type(screen.getByLabelText("API Key 1"), "sk-test-key-1234");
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

    await user.type(screen.getByLabelText("名称"), "adaptionlabs");
    await user.type(screen.getByLabelText("Base URL"), "https://api.example.com/v1");
    await user.type(screen.getByLabelText("API Key 1"), "sk-test-key-1234");
    await user.type(
      screen.getByPlaceholderText("添加模型 ID..."),
      "deepseek-v4-1-flash-1017{Enter}",
    );

    await user.click(screen.getByRole("button", { name: "添加模型别名" }));
    await user.type(screen.getByLabelText("deepseek-v4-1-flash-1017 的模型别名"), "deepseek-flash");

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
    await user.type(screen.getByLabelText("deepseek-v4-1-flash-1017 的模型别名"), "deepseek-flash");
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
    const authSelect = screen.getByRole("combobox", { name: "认证头" });
    await user.click(authSelect);
    await user.click(await screen.findByRole("option", { name: /x-api-key/ }));

    const priceInput = screen.getByLabelText("价格倍率");
    await user.clear(priceInput);
    await user.type(priceInput, "200");
    expect(screen.getByText("价格倍率须在 0 到 100 之间")).toBeVisible();
    await user.clear(priceInput);
    await user.type(priceInput, "1.5");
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

    expect(screen.getByLabelText("GCP 区域")).toHaveAttribute("list", "mgw-gcp-locations");
    expect(screen.getByRole("button", { name: "Anthropic（Claude rawPredict）" })).toBeVisible();

    await user.click(screen.getByRole("button", { name: /Express Mode/ }));
    expect(screen.queryByRole("button", { name: "Anthropic（Claude rawPredict）" })).toBeNull();
    expect(screen.getByTestId("vertex-express-google-only")).toBeVisible();
  });
});
