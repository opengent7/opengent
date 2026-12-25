import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { QueryClientProvider } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import type { GatewayAccount } from "~/features/model-gateway/api";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { useProviderAccounts } from "~/features/model-gateway/useProviderAccounts";
import { i18n } from "~/i18n";
import { createTestQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

function createWrapper() {
  const client = createTestQueryClient();
  return function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  };
}

describe("useProviderAccounts regressions", () => {
  it("assigns distinct tempIds when adding draft accounts or bulk-expanding within the same millisecond", () => {
    vi.spyOn(Date, "now").mockReturnValue(1_700_000_000_000);
    const { result } = renderHook(
      () =>
        useProviderAccounts({
          tenant: "acme",
          initial: null,
          editing: false,
          onBindDraftKeyDestinations: vi.fn(),
          onAllDraftKeysCleared: vi.fn(),
        }),
      { wrapper: createWrapper() },
    );

    act(() => {
      result.current.onAddDraftAccount();
      result.current.onAddDraftAccount();
    });

    const ids = result.current.draftAccounts.map((a) => a.tempId);
    expect(new Set(ids).size).toBe(3);

    const secondId = ids[1]!;
    const thirdId = ids[2]!;
    act(() => {
      result.current.onDraftLabelChange(secondId, "Primary");
      result.current.onDraftConcChange(secondId, "5");
      result.current.onDraftRpmChange(secondId, "60");
    });

    const second = result.current.draftAccounts.find((a) => a.tempId === secondId)!;
    const third = result.current.draftAccounts.find((a) => a.tempId === thirdId)!;
    expect(second).toMatchObject({ label: "Primary", maxConcurrency: "5", maxRpm: "60" });
    expect(third).toMatchObject({ label: "Key 3", maxConcurrency: "", maxRpm: "" });

    act(() => {
      result.current.onRemoveDraftAccount(secondId);
    });
    expect(result.current.draftAccounts.map((a) => a.tempId)).toEqual([ids[0]!, thirdId]);

    act(() => {
      result.current.onDraftKeyChange(ids[0]!, "sk-one-111111,sk-two-222222");
    });
    act(() => {
      result.current.onDraftKeyChange(thirdId, "sk-three-333333,sk-four-444444");
    });
    const expandedIds = result.current.draftAccounts.map((a) => a.tempId);
    expect(new Set(expandedIds).size).toBe(4);
  });

  it("uses unified limitRange validation across addExistingAccount and buildCreateAccountsPayload", async () => {
    const provider = makeGatewayProvider({ id: "mgw_1" });
    const toastSpy = vi.spyOn(toast, "add");
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({
      items: [] as GatewayAccount[],
    } as never);
    const createAccount = vi
      .spyOn(api.modelGateway, "createAccount")
      .mockResolvedValue({} as never);

    const { result } = renderHook(
      () =>
        useProviderAccounts({
          tenant: "acme",
          initial: provider,
          editing: true,
          onBindDraftKeyDestinations: vi.fn(),
          onAllDraftKeysCleared: vi.fn(),
        }),
      { wrapper: createWrapper() },
    );

    act(() => {
      result.current.onDraftKeyChange("k1", "sk-alpha-111111");
      result.current.onDraftConcChange("k1", "1001");
    });
    let buildMsg = "";
    try {
      result.current.buildCreateAccountsPayload();
    } catch (err) {
      buildMsg = (err as Error).message;
    }
    expect(buildMsg).toMatch(/0.*1000/);

    act(() => {
      result.current.onNewAccKeyChange("sk-beta-222222");
      result.current.onNewAccConcChange("1001");
    });
    act(() => {
      result.current.onSubmitAddAccount(false);
    });
    await waitFor(() =>
      expect(toastSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          type: "error",
          title: buildMsg,
        }),
      ),
    );
    expect(createAccount).not.toHaveBeenCalled();
  });

  it("shows friendly validation errors and redacts unexpected runtime errors via gatewayErrorMessage", async () => {
    const provider = makeGatewayProvider({ id: "mgw_1" });
    const toastSpy = vi.spyOn(toast, "add");
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({
      items: [] as GatewayAccount[],
    } as never);
    const createAccount = vi
      .spyOn(api.modelGateway, "createAccount")
      .mockRejectedValueOnce(new TypeError("internal secret url failed"))
      .mockRejectedValueOnce(new SyntaxError("raw json secret payload"));
    const updateAccount = vi
      .spyOn(api.modelGateway, "updateAccount")
      .mockRejectedValueOnce(new TypeError("internal secret url failed"));

    const { result } = renderHook(
      () =>
        useProviderAccounts({
          tenant: "acme",
          initial: provider,
          editing: true,
          onBindDraftKeyDestinations: vi.fn(),
          onAllDraftKeysCleared: vi.fn(),
        }),
      { wrapper: createWrapper() },
    );

    act(() => {
      result.current.onSubmitAddAccount(false);
    });
    await waitFor(() =>
      expect(toastSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          type: "error",
          title: i18n.t("modelGateway:validation.apiKey"),
        }),
      ),
    );
    toastSpy.mockClear();

    act(() => {
      result.current.onSaveLimits({ accountId: "acc_1", label: "   ", conc: "", rpm: "" });
    });
    await waitFor(() =>
      expect(toastSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          type: "error",
          title: i18n.t("modelGateway:validation.accountLabel"),
        }),
      ),
    );
    expect(createAccount).not.toHaveBeenCalled();
    expect(updateAccount).not.toHaveBeenCalled();
    toastSpy.mockClear();

    act(() => {
      result.current.onNewAccKeyChange("sk-gamma-333333");
    });
    act(() => {
      result.current.onSubmitAddAccount(false);
    });
    await waitFor(() =>
      expect(toastSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          type: "error",
          title: i18n.t("common:errors.network"),
        }),
      ),
    );
    expect(toastSpy.mock.calls[0]?.[0]).not.toMatchObject({
      title: expect.stringContaining("internal secret url failed"),
    });
    toastSpy.mockClear();

    act(() => {
      result.current.onSubmitAddAccount(false);
    });
    await waitFor(() =>
      expect(toastSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          type: "error",
          title: i18n.t("common:errors.generic"),
        }),
      ),
    );
    toastSpy.mockClear();

    act(() => {
      result.current.onSaveLimits({ accountId: "acc_1", label: "Primary", conc: "10", rpm: "60" });
    });
    await waitFor(() =>
      expect(toastSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          type: "error",
          title: i18n.t("common:errors.network"),
        }),
      ),
    );
    expect(toastSpy.mock.calls[0]?.[0]).not.toMatchObject({
      title: expect.stringContaining("internal secret url failed"),
    });
  });
});
