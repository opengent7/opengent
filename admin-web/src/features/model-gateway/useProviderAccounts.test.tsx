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

  it("bulk-creates existing accounts with concurrency 6 and preserves failed and unstarted keys in original order", async () => {
    const provider = makeGatewayProvider({ id: "mgw_1" });
    vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({
      items: [] as GatewayAccount[],
    } as never);

    let inFlight = 0;
    let maxInFlight = 0;
    let failKey2 = true;
    const createAccount = vi
      .spyOn(api.modelGateway, "createAccount")
      .mockImplementation(async ({ body }) => {
        inFlight += 1;
        maxInFlight = Math.max(maxInFlight, inFlight);
        const delay = body.api_key === "sk-key-0002" ? 1 : 12;
        await new Promise((r) => setTimeout(r, delay));
        inFlight -= 1;
        if (body.api_key === "sk-key-0002" && failKey2) {
          failKey2 = false;
          throw new Error("transient failure");
        }
        return {
          id: `mga_${body.api_key}`,
          provider_id: provider.id,
          account_label: body.account_label,
          auth_kind: "api_key",
          credential_last4: body.api_key.slice(-4),
          external_account_ref: "",
          status: "active",
          limits: {},
          created_at: "",
          updated_at: "",
        } as never;
      });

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

    const keys = Array.from({ length: 8 }, (_, i) => `sk-key-${String(i + 1).padStart(4, "0")}`);
    act(() => {
      result.current.onStartAddAccount();
      result.current.onNewAccKeyChange(keys.join(","));
    });
    act(() => {
      result.current.onSubmitAddAccount(false);
    });

    await waitFor(() => expect(createAccount).toHaveBeenCalledTimes(6));
    await waitFor(() => expect(result.current.addAccountPending).toBe(false));
    expect(maxInFlight).toBe(6);
    expect(result.current.newAccKey).toBe("sk-key-0002,sk-key-0007,sk-key-0008");

    const firstKey2Req = createAccount.mock.calls.find(
      ([req]) => req.body.api_key === "sk-key-0002",
    )![0] as { headers?: Record<string, string>; body: { account_label?: string } };

    act(() => {
      result.current.onSubmitAddAccount(false);
    });
    await waitFor(() => expect(result.current.addingAccount).toBe(false));

    const retryKey2Reqs = createAccount.mock.calls.filter(
      ([req]) => req.body.api_key === "sk-key-0002",
    );
    expect(retryKey2Reqs).toHaveLength(2);
    expect(
      (retryKey2Reqs[1]![0] as { headers?: Record<string, string> }).headers?.["Idempotency-Key"],
    ).toBe(firstKey2Req.headers?.["Idempotency-Key"]);
    expect(retryKey2Reqs[1]![0].body.account_label).toBe(firstKey2Req.body.account_label);
  });
});
