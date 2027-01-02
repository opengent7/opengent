import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayAccount, GatewayProvider } from "~/features/model-gateway/api";
import { useProviderAccounts } from "~/features/model-gateway/useProviderAccounts";
import { useProviderDraftGuard } from "~/features/model-gateway/useProviderDraftGuard";
import { useProviderModels } from "~/features/model-gateway/useProviderModels";

afterEach(() => vi.restoreAllMocks());

function createWrapper() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  };
}

describe("useProviderDraftGuard", () => {
  it("tracks async epochs and clears draft keys when URL origin changes on blur", () => {
    const { result } = renderHook(() => useProviderDraftGuard());
    expect(result.current.getEpoch()).toBe(0);
    expect(result.current.isEpochCurrent(0)).toBe(true);

    const next = result.current.setEpoch();
    expect(next).toBe(1);
    expect(result.current.isEpochCurrent(0)).toBe(false);
    expect(result.current.isEpochCurrent(1)).toBe(true);

    const initialUrls = {
      chat: "https://api.openai.com/v1",
      responses: "",
      anthropic: "",
      gemini: "",
      models: "",
    };
    result.current.bindKeyDestinationsIfUnbound(false, initialUrls, null, null, undefined);

    const clearDraftKeysUi = vi.fn();
    result.current.handleUrlInputBlur(
      {
        editing: false,
        baseApi: "chat",
        urls: { ...initialUrls, chat: "https://evil.example.com/v1" },
        selectedPresetId: null,
        selectedRegionId: null,
        upstreamProvider: undefined,
        hasDraftKey: true,
        keyBinding: result.current.getKeyBinding(),
        contextEpoch: result.current.getEpoch(),
      },
      clearDraftKeysUi,
    );
    expect(clearDraftKeysUi).toHaveBeenCalledTimes(1);
  });
});

describe("useProviderAccounts", () => {
  it("splits bulk pasted keys into draft rows and builds validated create payloads", () => {
    const onBind = vi.fn();
    const onCleared = vi.fn();
    const { result } = renderHook(
      () =>
        useProviderAccounts({
          tenant: "acme",
          initial: null,
          editing: false,
          onBindDraftKeyDestinations: onBind,
          onAllDraftKeysCleared: onCleared,
        }),
      { wrapper: createWrapper() },
    );

    act(() => {
      result.current.onDraftKeyChange("k1", "sk-alpha-111111\nsk-beta-222222");
    });
    expect(onBind).toHaveBeenCalledTimes(1);
    expect(result.current.draftAccounts).toHaveLength(2);
    expect(result.current.firstDraftKey).toBe("sk-alpha-111111");
    expect(result.current.buildCreateAccountsPayload()).toEqual([
      {
        auth_kind: "api_key",
        account_label: "Key 1",
        api_key: "sk-alpha-111111",
        status: "active",
        limits: undefined,
      },
      {
        auth_kind: "api_key",
        account_label: "Key 2",
        api_key: "sk-beta-222222",
        status: "active",
        limits: undefined,
      },
    ]);

    act(() => {
      result.current.clearDraftKeysUi();
    });
    expect(result.current.hasDraftKey).toBe(false);
  });

  it("rejects trailing-garbage numeric limits and fires onAllDraftKeysCleared when removing the last keyed row", () => {
    const onBind = vi.fn();
    const onCleared = vi.fn();
    const { result } = renderHook(
      () =>
        useProviderAccounts({
          tenant: "acme",
          initial: null,
          editing: false,
          onBindDraftKeyDestinations: onBind,
          onAllDraftKeysCleared: onCleared,
        }),
      { wrapper: createWrapper() },
    );

    act(() => {
      result.current.onDraftKeyChange("k1", "sk-alpha-111111");
      result.current.onDraftConcChange("k1", "12abc");
    });
    expect(() => result.current.buildCreateAccountsPayload()).toThrow();

    act(() => {
      result.current.onDraftConcChange("k1", "");
      result.current.onDraftRpmChange("k1", "50x");
    });
    expect(() => result.current.buildCreateAccountsPayload()).toThrow();

    act(() => {
      result.current.onDraftRpmChange("k1", "60");
    });
    expect(result.current.buildCreateAccountsPayload()).toEqual([
      {
        auth_kind: "api_key",
        account_label: "Key 1",
        api_key: "sk-alpha-111111",
        status: "active",
        limits: { max_concurrency: undefined, max_rpm: 60 },
      },
    ]);

    act(() => {
      result.current.onAddDraftAccount();
    });
    const keyedRowId = result.current.draftAccounts[0]!.tempId;
    act(() => {
      result.current.onRemoveDraftAccount(keyedRowId);
    });
    expect(onCleared).toHaveBeenCalledTimes(1);
    expect(result.current.hasDraftKey).toBe(false);
  });

  it("bulk-creates existing provider accounts and records delete success and failure states", async () => {
    const provider = {
      id: "mgw_1",
      name: "OpenAI",
      status: "active",
      provider_kind: "native",
    } as GatewayProvider;
    const account = {
      id: "acc_1",
      account_label: "Key 1",
      credential_last4: "1111",
      status: "active",
      limits: {},
    } as GatewayAccount;

    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [account] } as never);
    const createAccount = vi
      .spyOn(api.modelGateway, "createAccount")
      .mockResolvedValue({} as never);
    const deleteAccount = vi
      .spyOn(api.modelGateway, "deleteAccount")
      .mockRejectedValueOnce(new Error("delete-failed"))
      .mockResolvedValueOnce(undefined as never);

    const { result } = renderHook(
      () =>
        useProviderAccounts({
          tenant: "acme",
          initial: provider,
          editing: true,
          onBindDraftKeyDestinations: () => {},
          onAllDraftKeysCleared: () => {},
        }),
      { wrapper: createWrapper() },
    );

    await waitFor(() => expect(result.current.existingAccounts).toHaveLength(1));

    act(() => {
      result.current.onStartAddAccount();
      result.current.onNewAccKeyChange("sk-bulk-aaaa1111,sk-bulk-bbbb2222");
    });
    act(() => {
      result.current.onSubmitAddAccount(false);
    });

    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(result.current.addingAccount).toBe(false));

    act(() => {
      result.current.onRequestDeleteAccount(account);
    });
    let deleteErr: unknown;
    await act(async () => {
      try {
        await result.current.onConfirmDeleteAccount();
      } catch (err) {
        deleteErr = err;
      }
    });
    expect(deleteErr).toBeInstanceOf(Error);
    expect((deleteErr as Error).message).toBe("delete-failed");
    expect(result.current.deletingAccount?.id).toBe("acc_1");
    expect(result.current.deleteAccountError).toBeInstanceOf(Error);

    await act(async () => {
      await result.current.onConfirmDeleteAccount();
    });
    expect(deleteAccount).toHaveBeenCalledTimes(2);
    expect(result.current.deletingAccount).toBeNull();
  });
});

describe("useProviderModels", () => {
  it("adds manual models, applies preset models, and filters by tab and query", () => {
    const { result } = renderHook(
      () =>
        useProviderModels({
          tenant: "acme",
          initial: null,
          editing: false,
          initialFetchModels: true,
          defaultAutoPublishRoutes: false,
          baseApi: "chat",
          currentDraftUrls: () => ({
            chat: "https://api.openai.com/v1",
            responses: "",
            anthropic: "",
            gemini: "",
            models: "",
          }),
        }),
      { wrapper: createWrapper() },
    );

    act(() => {
      result.current.applyPresetSelection(["gpt-6", "o4-mini"], ["chat"], ["chat"], true);
      result.current.onManualModelInputChange("custom-coder");
    });
    act(() => {
      result.current.onAddManualModel();
    });

    expect(result.current.mergedModels.map((m) => m.id)).toEqual([
      "gpt-6",
      "o4-mini",
      "custom-coder",
    ]);
    expect(result.current.selectedModels.map((m) => m.id)).toEqual(["custom-coder"]);

    act(() => {
      result.current.onModelFilterChange("coder");
    });
    expect(result.current.familyGroups.flatMap((g) => g.items.map((m) => m.id))).toEqual([
      "custom-coder",
    ]);
  });

  it("selects latest per family directly, replaces older selections in scope, and switches to selected tab", () => {
    const { result } = renderHook(
      () =>
        useProviderModels({
          tenant: "acme",
          initial: null,
          editing: false,
          initialFetchModels: true,
          defaultAutoPublishRoutes: false,
          baseApi: "chat",
          currentDraftUrls: () => ({
            chat: "https://modelflare.dev/v1",
            responses: "",
            anthropic: "",
            gemini: "",
            models: "",
          }),
        }),
      { wrapper: createWrapper() },
    );

    const discovered = [
      "claude-3-haiku-20240307",
      "claude-sonnet-4-20250514",
      "claude-opus-5-5",
      "claude-sonnet-5-5",
      "claude-haiku-5-5",
      "gpt-4o-2024-08-06",
      "gpt-6.2-sol",
      "gpt-6.1-sol",
      "gpt-5.6-sol",
      "grok-4.7",
    ].map((id) => ({
      id,
      discoveredProtocol: "chat" as const,
      discoveredBaseUrl: "https://modelflare.dev/v1",
      discoveredModelsUrl: "",
    }));

    act(() => {
      result.current.setDiscoveredModels(discovered);
      result.current.onToggleModelSelected("claude-3-haiku-20240307", true);
    });
    expect(result.current.selectedModels.map((m) => m.id)).toEqual(["claude-3-haiku-20240307"]);

    act(() => {
      result.current.onSelectLatestPerFamily();
    });

    expect(result.current.modelTab).toBe("selected");
    expect(result.current.selectedModels.map((m) => m.id)).toEqual([
      "claude-opus-5-5",
      "claude-sonnet-5-5",
      "claude-haiku-5-5",
      "gpt-6.2-sol",
      "gpt-6.1-sol",
      "gpt-5.6-sol",
      "grok-4.7",
    ]);

    act(() => {
      result.current.onToggleModelSelected("gpt-4o-2024-08-06", true);
      result.current.onToggleModelSelected("claude-3-haiku-20240307", true);
      result.current.onModelFilterChange("gpt");
    });
    act(() => {
      result.current.onSelectLatestPerFamily();
    });
    expect(result.current.selectedModels.map((m) => m.id)).not.toContain("gpt-4o-2024-08-06");
    expect(result.current.selectedModels.map((m) => m.id)).toContain("claude-3-haiku-20240307");
  });

  it("handles 2,000 discovered models across filter, tab, toggle, and filtered select-all/none transitions", () => {
    const { result } = renderHook(
      () =>
        useProviderModels({
          tenant: "acme",
          initial: null,
          editing: false,
          initialFetchModels: true,
          defaultAutoPublishRoutes: false,
          baseApi: "chat",
          currentDraftUrls: () => ({
            chat: "https://api.openai.com/v1",
            responses: "",
            anthropic: "",
            gemini: "",
            models: "",
          }),
        }),
      { wrapper: createWrapper() },
    );

    const discovered = Array.from({ length: 2000 }, (_, i) => ({
      id: i % 2 === 0 ? `gpt-5-model-${String(i).padStart(4, "0")}` : `claude-4-model-${i}`,
      display_name: `Display ${i}`,
      discoveredProtocol: "chat" as const,
      discoveredBaseUrl: "https://api.openai.com/v1",
      discoveredModelsUrl: "",
    }));

    act(() => {
      result.current.setDiscoveredModels(discovered);
    });
    expect(result.current.mergedModels).toHaveLength(2000);
    expect(result.current.isDirty).toBe(false);
    expect(result.current.familyGroups.map((g) => g.family)).toEqual(["Claude", "OpenAI"]);

    act(() => {
      result.current.onModelFilterChange("gpt-5-model-001");
    });
    expect(result.current.familyGroups).toHaveLength(1);
    expect(result.current.familyGroups[0]?.family).toBe("OpenAI");
    expect(result.current.familyGroups[0]?.items).toHaveLength(5);

    act(() => {
      result.current.onSelectAllFiltered();
    });
    expect(result.current.selectedCount).toBe(5);
    expect(result.current.isDirty).toBe(true);

    act(() => {
      result.current.onModelTabChange("selected");
    });
    expect(result.current.familyGroups.flatMap((g) => g.items)).toHaveLength(5);

    act(() => {
      result.current.onSelectNoneFiltered();
    });
    expect(result.current.selectedCount).toBe(0);
    expect(result.current.isDirty).toBe(false);
  });

  it("skips no-op reconcileForUrls updates when configured protocols remain compatible", () => {
    const { result } = renderHook(
      () =>
        useProviderModels({
          tenant: "acme",
          initial: null,
          editing: false,
          initialFetchModels: true,
          defaultAutoPublishRoutes: false,
          baseApi: "chat",
          currentDraftUrls: () => ({
            chat: "https://api.openai.com/v1",
            responses: "",
            anthropic: "",
            gemini: "",
            models: "",
          }),
        }),
      { wrapper: createWrapper() },
    );

    act(() => {
      result.current.onManualModelInputChange("gpt-5");
    });
    act(() => {
      result.current.onAddManualModel();
    });
    const mergedBefore = result.current.mergedModels;
    const overridesBefore = result.current.protocolOverrides;

    act(() => {
      result.current.reconcileForUrls({
        chat: "https://api.openai.com/v1/extra",
        responses: "",
        anthropic: "",
        gemini: "",
        models: "",
      });
    });

    expect(result.current.mergedModels).toBe(mergedBefore);
    expect(result.current.protocolOverrides).toBe(overridesBefore);
  });

  it.each([true, false])(
    "tracks explicit user auto-publish opt-in when toggling off then on (defaultAutoPublishRoutes=%s)",
    (defaultAutoPublishRoutes) => {
      const { result } = renderHook(
        () =>
          useProviderModels({
            tenant: "acme",
            initial: null,
            editing: true,
            initialFetchModels: true,
            defaultAutoPublishRoutes,
            baseApi: "chat",
            currentDraftUrls: () => ({
              chat: "https://api.openai.com/v1",
              responses: "",
              anthropic: "",
              gemini: "",
              models: "",
            }),
          }),
        { wrapper: createWrapper() },
      );

      expect(result.current.autoPublishRoutes).toBe(defaultAutoPublishRoutes);
      expect(result.current.explicitlyEnabledAutoPublish).toBe(false);

      act(() => {
        result.current.onAutoPublishRoutesChange(false);
      });
      expect(result.current.autoPublishRoutes).toBe(false);
      expect(result.current.explicitlyEnabledAutoPublish).toBe(false);

      act(() => {
        result.current.onAutoPublishRoutesChange(true);
      });
      expect(result.current.autoPublishRoutes).toBe(true);
      expect(result.current.explicitlyEnabledAutoPublish).toBe(true);
    },
  );
});
