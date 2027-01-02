import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { type GatewayProvider, modelGatewayKeys } from "~/features/model-gateway/api";
import { ProviderEditorSheet } from "~/features/model-gateway/components/ProviderEditorSheet";
import {
  CREATED_PROVIDER,
  setupProviderEditorSheet as setup,
} from "~/features/model-gateway/components/providerEditorSheetTestHelpers";
import { fillInput, renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

describe("ProviderEditorSheet", () => {
  it("detects protocols, applies URLs, fetches family-grouped models, and atomically creates provider", async () => {
    const user = userEvent.setup();
    const { detect, fetchUpstream, create, onSaved } = setup();

    await fillInput(user, screen.getByLabelText("名称"), "基元律动");
    const urlInput = screen.getByLabelText("Base URL");
    await fillInput(user, urlInput, "https://tokenrhythm.studio/v1");

    const keyInput = screen.getByLabelText("API Key 1");
    expect(keyInput).toHaveAttribute("type", "password");
    await fillInput(user, keyInput, "sk-tr-secret-09DI");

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
    await fillInput(user, urlInput, "https://tokenrhythm.studio/v1");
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
    await fillInput(user, nameInput, "Legacy Relay Renamed");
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
    await fillInput(user, urlInput, "https://tokenrhythm.studio/v1");
    await user.click(screen.getByRole("button", { name: "检测协议" }));
    await waitFor(() => expect(detect).toHaveBeenCalledTimes(1));

    const applyBtn = await screen.findByRole("button", { name: "使用检测结果" });
    expect(applyBtn).toBeEnabled();

    await fillInput(user, urlInput, "/extra");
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
    await fillInput(user, keyInput, "sk-first-key-1111,sk-second-key-2222,sk-third-key-3333");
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
    await fillInput(user, manualInput, "gpt-5");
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
    await fillInput(user, manualInput, "claude-sonnet-4-5");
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
    await fillInput(user, keyInput, "sk-new-key-1111,sk-new-key-2222");
    await user.click(screen.getByRole("button", { name: "添加" }));

    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(2));
    expect(createAccount.mock.calls[0]![0].body.account_label).toBe("Key 3");
    expect(createAccount.mock.calls[1]![0].body.account_label).toBe("Key 4");
  });

  it("preserves existing draft key when pasting multiline keys at caret in create mode", async () => {
    const user = userEvent.setup();
    renderWithQueryClient(<ProviderEditorSheet tenant="acme" initial={null} onClose={vi.fn()} />);

    const key1 = screen.getByLabelText("API Key 1") as HTMLInputElement;
    await fillInput(user, key1, "sk-existing-key-1111");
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
    await fillInput(user, screen.getByPlaceholderText(/输入 API Key/), "sk-idempotent-1111");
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
    await fillInput(user, screen.getByPlaceholderText("账户名称（如 Key 1）"), "Team");
    await fillInput(
      user,
      screen.getByPlaceholderText(/输入 API Key/),
      "sk-team-a-1111,sk-team-b-2222",
    );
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
    await fillInput(
      user,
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
    await fillInput(
      user,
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
    await fillInput(
      user,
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

  it("skips route-group listing on rename-only edit even with defaultAutoPublishRoutes enabled", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      security_policy: { model_gateway_auto_groups: false },
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({
      items: [
        {
          id: "mce_1",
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
        },
      ],
    });
    const updateProvider = vi
      .spyOn(api.modelGateway, "updateProvider")
      .mockResolvedValue({ ...CREATED_PROVIDER, name: "Renamed Provider" });
    const listGroups = vi.spyOn(api.modelRouteGroups, "list");
    const onClose = vi.fn();

    renderWithQueryClient(
      <ProviderEditorSheet
        tenant="acme"
        initial={CREATED_PROVIDER}
        defaultAutoPublishRoutes
        onClose={onClose}
      />,
    );

    await waitFor(() => expect(api.modelGateway.listModelCatalogEntries).toHaveBeenCalled());
    const nameInput = await screen.findByLabelText("名称");
    await user.clear(nameInput);
    await fillInput(user, nameInput, "Renamed Provider");
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(updateProvider).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
    expect(listGroups).not.toHaveBeenCalled();
  });

  it("aborts remaining queued catalog sync and auto-publish calls when unmounted mid-save", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      security_policy: { model_gateway_auto_groups: false },
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    const catalog = Array.from({ length: 18 }, (_, i) => ({
      id: `mce_${i}`,
      provider_id: CREATED_PROVIDER.id,
      backend_model: `model-${i}`,
      backend_route_ref: "",
      model_slug: `model-${i}`,
      display_name: `Model ${i}`,
      protocols: ["chat" as const],
      source: "manual" as const,
      enabled: false,
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    }));
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: catalog });
    vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue(CREATED_PROVIDER);
    const resolvers: (() => void)[] = [];
    let catalogCalls = 0;
    vi.spyOn(api.modelGateway, "updateModelCatalogEntry").mockImplementation(async ({ path }) => {
      catalogCalls += 1;
      await new Promise<void>((resolve) => {
        if (catalogCalls <= 6) resolvers.push(resolve);
        else resolve();
      });
      return catalog.find((c) => c.id === path.model)!;
    });
    const listGroups = vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });

    const { unmount } = renderWithQueryClient(
      <ProviderEditorSheet
        tenant="acme"
        initial={CREATED_PROVIDER}
        defaultAutoPublishRoutes
        onClose={vi.fn()}
      />,
    );

    await waitFor(() => expect(api.modelGateway.listModelCatalogEntries).toHaveBeenCalled());
    await user.click(await screen.findByRole("button", { name: "全选" }));
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(catalogCalls).toBe(6));

    unmount();
    for (const r of resolvers) r();
    await new Promise((r) => setTimeout(r, 60));

    expect(catalogCalls).toBe(6);
    expect(listGroups).not.toHaveBeenCalled();
  });

  it("scopes save invalidations via catalogRouteFilters so immutable revision detail caches stay valid", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue(CREATED_PROVIDER);
    const onClose = vi.fn();

    const { queryClient } = renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={onClose} />,
    );
    const affectedRevDetailKey = [
      ...modelGatewayKeys.revisions("acme", "mrg_affected"),
      "detail",
      "mrr_1",
    ] as const;
    const affectedRevPageKey = [
      ...modelGatewayKeys.revisions("acme", "mrg_affected"),
      "page",
      "",
    ] as const;
    const unrelatedGroupKey = modelGatewayKeys.routeGroup("acme", "mrg_unrelated");
    queryClient.setQueryData(modelGatewayKeys.routeGroup("acme", "mrg_affected"), {
      id: "mrg_affected",
      managed_mode: "manual",
      members: [{ provider_id: CREATED_PROVIDER.id }],
    });
    queryClient.setQueryData(unrelatedGroupKey, {
      id: "mrg_unrelated",
      managed_mode: "manual",
      members: [{ provider_id: "mgw_other" }],
    });
    queryClient.setQueryData(affectedRevDetailKey, { id: "mrr_1" });
    queryClient.setQueryData(affectedRevPageKey, { items: [] });

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));

    expect(queryClient.getQueryState(affectedRevDetailKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(unrelatedGroupKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(affectedRevPageKey)?.isInvalidated).toBe(true);
    expect(
      queryClient.getQueryState(modelGatewayKeys.routeGroup("acme", "mrg_affected"))?.isInvalidated,
    ).toBe(true);
  });

  it("does not proactively disable an active sibling provider based on stale disabled QueryCache state", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      security_policy: { model_gateway_auto_groups: false },
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({
      items: [
        {
          id: "mce_0",
          provider_id: CREATED_PROVIDER.id,
          backend_model: "gpt-5",
          backend_route_ref: "",
          model_slug: "gpt-5",
          display_name: "GPT 5",
          protocols: ["chat"],
          source: "manual",
          enabled: false,
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    });
    vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue(CREATED_PROVIDER);
    vi.spyOn(api.modelGateway, "updateModelCatalogEntry").mockResolvedValue({
      id: "mce_0",
      provider_id: CREATED_PROVIDER.id,
      backend_model: "gpt-5",
      backend_route_ref: "",
      model_slug: "gpt-5",
      display_name: "GPT 5",
      protocols: ["chat"],
      source: "manual",
      enabled: true,
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });
    const getProviderSpy = vi.spyOn(api.modelGateway, "getProvider");
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [
        {
          id: "mrg_gpt5",
          name: "gpt-5",
          model_slug: "gpt-5",
          description: "",
          strategy: "order",
          status: "published",
          draft_version: 2,
          published_revision_id: "mrr_1",
          has_unpublished_changes: false,
          members: [
            {
              id: "mrm_b",
              provider_id: "mgw_sibling_b",
              backend_model: "gpt-5",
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
    const updateGroupSpy = vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue({
      id: "mrg_gpt5",
      name: "gpt-5",
      model_slug: "gpt-5",
      description: "",
      strategy: "order",
      status: "published",
      draft_version: 3,
      published_revision_id: "mrr_2",
      has_unpublished_changes: false,
      members: [],
      allowed_project_ids: [],
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });
    const onClose = vi.fn();

    const { queryClient } = renderWithQueryClient(
      <ProviderEditorSheet
        tenant="acme"
        initial={CREATED_PROVIDER}
        defaultAutoPublishRoutes
        onClose={onClose}
      />,
    );
    const staleDisabledSibling = {
      ...CREATED_PROVIDER,
      id: "mgw_sibling_b",
      status: "disabled" as const,
    };
    queryClient.setQueryData([...modelGatewayKeys.providers("acme"), "page", ""], {
      items: [CREATED_PROVIDER, staleDisabledSibling],
    });
    queryClient.setQueryData(
      modelGatewayKeys.provider("acme", "mgw_sibling_b"),
      staleDisabledSibling,
    );

    await waitFor(() => expect(api.modelGateway.listModelCatalogEntries).toHaveBeenCalled());
    await user.click(await screen.findByRole("button", { name: /gpt-5/ }));
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(updateGroupSpy).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
    expect(getProviderSpy).not.toHaveBeenCalled();
    const sentMembers = updateGroupSpy.mock.calls[0]![0].body.members!;
    const siblingMember = sentMembers.find((m) => m.id === "mrm_b");
    expect(siblingMember).toEqual(
      expect.objectContaining({
        id: "mrm_b",
        provider_id: "mgw_sibling_b",
      }),
    );
    expect(siblingMember?.enabled).not.toBe(false);
    expect(sentMembers).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          provider_id: CREATED_PROVIDER.id,
          backend_model: "gpt-5",
          enabled: true,
        }),
      ]),
    );
  });

  it.each([true, false])(
    "publishes unchanged provider models when user explicitly re-checks auto-publish (defaultAutoPublishRoutes=%s)",
    async (defaultAutoPublishRoutes) => {
      const user = userEvent.setup();
      vi.spyOn(api.tenants, "get").mockResolvedValue({
        id: "tnt_acme",
        slug: "acme",
        name: "Acme",
        status: "active",
        security_policy: { model_gateway_auto_groups: false },
      } as never);
      vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
      vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
      vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({
        items: [
          {
            id: "mce_0",
            provider_id: CREATED_PROVIDER.id,
            backend_model: "gpt-5",
            backend_route_ref: "",
            model_slug: "gpt-5",
            display_name: "GPT 5",
            protocols: ["chat"],
            source: "manual",
            enabled: true,
            created_at: "2026-12-05T08:00:00Z",
            updated_at: "2026-12-05T08:00:00Z",
          },
        ],
      });
      vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue(CREATED_PROVIDER);
      const listGroups = vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
      const createGroup = vi.spyOn(api.modelRouteGroups, "create").mockResolvedValue({
        id: "mrg_gpt5",
        name: "gpt-5",
        model_slug: "gpt-5",
        description: "",
        strategy: "order",
        status: "published",
        draft_version: 1,
        published_revision_id: "mrr_1",
        has_unpublished_changes: false,
        members: [],
        allowed_project_ids: [],
        created_at: "2026-12-05T08:00:00Z",
        updated_at: "2026-12-05T08:00:00Z",
      });
      const onClose = vi.fn();

      renderWithQueryClient(
        <ProviderEditorSheet
          tenant="acme"
          initial={CREATED_PROVIDER}
          defaultAutoPublishRoutes={defaultAutoPublishRoutes}
          onClose={onClose}
        />,
      );

      await waitFor(() => expect(api.modelGateway.listModelCatalogEntries).toHaveBeenCalled());
      const checkbox = await screen.findByRole("checkbox", {
        name: "为所选模型创建或更新同名路由组，并在保存后立即发布",
      });
      if (defaultAutoPublishRoutes) {
        await user.click(checkbox);
        expect(checkbox).not.toBeChecked();
      }
      await user.click(checkbox);
      expect(checkbox).toBeChecked();

      await user.click(screen.getByRole("button", { name: "保存" }));
      await waitFor(() => expect(createGroup).toHaveBeenCalledTimes(1));
      await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
      expect(listGroups).toHaveBeenCalledTimes(1);
    },
  );

  it("invalidates provider, catalog, and affected route caches on unmount mid-catalog-sync and after delayed catalog commit settles", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      security_policy: { model_gateway_auto_groups: false },
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
    const catalog = Array.from({ length: 12 }, (_, i) => ({
      id: `mce_${i}`,
      provider_id: CREATED_PROVIDER.id,
      backend_model: `model-${i}`,
      backend_route_ref: "",
      model_slug: `model-${i}`,
      display_name: `Model ${i}`,
      protocols: ["chat" as const],
      source: "manual" as const,
      enabled: false,
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    }));
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: catalog });
    vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue({
      ...CREATED_PROVIDER,
      name: "Updated Before Unmount",
    });
    const receivedSignals: (AbortSignal | undefined)[] = [];
    const resolvers: (() => void)[] = [];
    vi.spyOn(api.modelGateway, "updateModelCatalogEntry").mockImplementation(
      async ({ path, signal }) => {
        receivedSignals.push(signal);
        await new Promise<void>((resolve) => {
          resolvers.push(resolve);
        });
        return catalog.find((c) => c.id === path.model)!;
      },
    );

    const { queryClient, unmount } = renderWithQueryClient(
      <ProviderEditorSheet tenant="acme" initial={CREATED_PROVIDER} onClose={vi.fn()} />,
    );

    const providersListKey = [...modelGatewayKeys.providers("acme"), "page", ""] as const;
    const providerDetailKey = modelGatewayKeys.provider("acme", CREATED_PROVIDER.id);
    const accountsKey = [...modelGatewayKeys.accounts("acme", CREATED_PROVIDER.id), "all"] as const;
    const affectedGroupKey = modelGatewayKeys.routeGroup("acme", "mrg_affected");
    const affectedRevPageKey = [
      ...modelGatewayKeys.revisions("acme", "mrg_affected"),
      "page",
      "",
    ] as const;
    const affectedRevDetailKey = [
      ...modelGatewayKeys.revisions("acme", "mrg_affected"),
      "detail",
      "mrr_1",
    ] as const;
    const unrelatedGroupKey = modelGatewayKeys.routeGroup("acme", "mrg_unrelated");

    queryClient.setQueryData(providersListKey, { items: [CREATED_PROVIDER] });
    queryClient.setQueryData(providerDetailKey, CREATED_PROVIDER);
    queryClient.setQueryData(accountsKey, []);
    queryClient.setQueryData(affectedGroupKey, {
      id: "mrg_affected",
      managed_mode: "manual",
      members: [{ provider_id: CREATED_PROVIDER.id }],
    });
    queryClient.setQueryData(affectedRevPageKey, { items: [] });
    queryClient.setQueryData(affectedRevDetailKey, { id: "mrr_1" });
    queryClient.setQueryData(unrelatedGroupKey, {
      id: "mrg_unrelated",
      managed_mode: "manual",
      members: [{ provider_id: "mgw_other" }],
    });

    await waitFor(() => expect(api.modelGateway.listModelCatalogEntries).toHaveBeenCalled());
    await user.click(await screen.findByRole("button", { name: "全选" }));
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(receivedSignals).toHaveLength(6));

    unmount();

    await waitFor(() =>
      expect(queryClient.getQueryState(providerDetailKey)?.isInvalidated).toBe(true),
    );
    expect(receivedSignals.every((s) => s?.aborted === true)).toBe(true);
    expect(queryClient.getQueryState(providersListKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(accountsKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(affectedGroupKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(affectedRevPageKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(affectedRevDetailKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(unrelatedGroupKey)?.isInvalidated).toBe(false);

    queryClient.setQueryData(providerDetailKey, {
      ...CREATED_PROVIDER,
      name: "Refetched Before Late Commit",
    });
    expect(queryClient.getQueryState(providerDetailKey)?.isInvalidated).toBe(false);

    for (const r of resolvers) r();
    await waitFor(() =>
      expect(queryClient.getQueryState(providerDetailKey)?.isInvalidated).toBe(true),
    );
    expect(receivedSignals).toHaveLength(6);
  });
});
