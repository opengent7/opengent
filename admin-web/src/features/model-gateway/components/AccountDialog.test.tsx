import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { modelGatewayKeys } from "~/features/model-gateway/api";
import {
  AccountDialog,
  isValidServiceTokenJson,
} from "~/features/model-gateway/components/AccountDialog";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

describe("isValidServiceTokenJson", () => {
  it.each([
    ['{"access_key_id":"AKIA123","secret_access_key":"secret"}', true],
    ['{"client_email":"sa@proj.iam.gserviceaccount.com","private_key":"pem"}', true],
    ['{"key":"tok"}', true],
    ["{}", false],
    ["[]", false],
    ['["a","b"]', false],
    ['[{"access_key_id":"AKIA123"}]', false],
    ['"string-value"', false],
    ["12345", false],
    ["true", false],
    ["null", false],
    ["{not-json", false],
    ["", false],
  ] as const)("isValidServiceTokenJson(%j) -> %s", (input, expected) => {
    expect(isValidServiceTokenJson(input)).toBe(expected);
  });
});

describe("AccountDialog service_token JSON validation", () => {
  it("rejects array, empty object, and primitive JSON with a clear error and accepts valid JSON object", async () => {
    const createAccount = vi.spyOn(api.modelGateway, "createAccount").mockResolvedValue({
      id: "mga_1",
      provider_id: "mgp_1",
      account_label: "Bedrock Prod",
      auth_kind: "service_token",
      status: "active",
      credential_last4: "1234",
      external_account_ref: "",
      limits: {},
      created_at: "2026-10-20T08:00:00Z",
      updated_at: "2026-10-20T08:00:00Z",
    } as never);
    const onClose = vi.fn();
    const user = userEvent.setup();

    renderWithQueryClient(
      <AccountDialog
        tenant="acme"
        providerId="mgp_1"
        mode="create"
        account={null}
        onClose={onClose}
      />,
    );

    await fillInput(
      user,
      screen.getByLabelText(i18n.t("modelGateway:accounts.fields.label")),
      "Bedrock Prod",
    );
    await user.click(
      screen.getByRole("button", { name: i18n.t("modelGateway:accounts.serviceTokenMode") }),
    );
    const input = screen.getByLabelText(i18n.t("modelGateway:accounts.fields.apiKey"));
    const save = screen.getByRole("button", { name: i18n.t("common:actions.save") });

    for (const invalid of ["[]", "{}", '"hello"', "42"]) {
      await user.clear(input);
      await user.click(input);
      await user.paste(invalid);
      await user.click(save);
      expect(
        await screen.findByText(i18n.t("modelGateway:validation.serviceTokenJson")),
      ).toBeVisible();
      expect(createAccount).not.toHaveBeenCalled();
    }

    const validJson = '{"access_key_id":"AKIA1234","secret_access_key":"sec"}';
    await user.clear(input);
    await user.click(input);
    await user.paste(validJson);
    await user.click(save);

    await waitFor(() =>
      expect(createAccount).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { provider: "mgp_1" },
        body: {
          account_label: "Bedrock Prod",
          auth_kind: "service_token",
          api_key: validJson,
          status: "active",
          limits: {},
        },
      }),
    );
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("creates bulk accounts with bounded concurrency 6 without double invalidation on success", async () => {
    let inFlight = 0;
    let maxInFlight = 0;
    const createAccount = vi
      .spyOn(api.modelGateway, "createAccount")
      .mockImplementation(async ({ body }) => {
        inFlight += 1;
        maxInFlight = Math.max(maxInFlight, inFlight);
        await new Promise((r) => setTimeout(r, 8));
        inFlight -= 1;
        return {
          id: `mga_${body.account_label}`,
          provider_id: "mgp_1",
          account_label: body.account_label,
          auth_kind: "api_key",
          status: "active",
          credential_last4: body.api_key.slice(-4),
          external_account_ref: "",
          limits: {},
          created_at: "2026-10-20T08:00:00Z",
          updated_at: "2026-10-20T08:00:00Z",
        } as never;
      });
    const onClose = vi.fn();
    const user = userEvent.setup();

    const { queryClient } = renderWithQueryClient(
      <AccountDialog
        tenant="acme"
        providerId="mgp_1"
        mode="create"
        account={null}
        onClose={onClose}
      />,
    );
    const invSpy = vi.spyOn(queryClient, "invalidateQueries");

    await fillInput(
      user,
      screen.getByLabelText(i18n.t("modelGateway:accounts.fields.label")),
      "Pool",
    );
    await user.click(
      screen.getByRole("button", { name: i18n.t("modelGateway:accounts.bulkMode") }),
    );
    const bulkInput = screen.getByLabelText(i18n.t("modelGateway:accounts.fields.apiKey"));
    const keys = Array.from({ length: 12 }, (_, i) => `sk-key-${String(i + 1).padStart(4, "0")}`);
    await user.click(bulkInput);
    await user.paste(keys.join("\n"));
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
    expect(createAccount).toHaveBeenCalledTimes(12);
    expect(maxInFlight).toBe(6);
    expect(createAccount.mock.calls.map(([req]) => req.body.account_label)).toEqual(
      Array.from({ length: 12 }, (_, i) => `Pool #${i + 1}`),
    );
    const accountsInv = invSpy.mock.calls.filter(
      ([filter]) =>
        JSON.stringify(filter?.queryKey) ===
        JSON.stringify(["tenant", "acme", "model-gateway", "accounts", "mgp_1"]),
    );
    expect(accountsInv).toHaveLength(1);
  });

  it("scopes AccountDialog invalidations via catalogRouteFilters without wiping immutable revision details", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "createAccount").mockResolvedValue({
      id: "mga_1",
      provider_id: "mgp_1",
      account_label: "Key 1",
      auth_kind: "api_key",
      status: "active",
      credential_last4: "1234",
      external_account_ref: "",
      limits: {},
      created_at: "2026-10-20T08:00:00Z",
      updated_at: "2026-10-20T08:00:00Z",
    } as never);
    const onClose = vi.fn();
    const { queryClient } = renderWithQueryClient(
      <AccountDialog
        tenant="acme"
        providerId="mgp_1"
        mode="create"
        account={null}
        onClose={onClose}
      />,
    );
    queryClient.setQueryData(modelGatewayKeys.routeGroup("acme", "mrg_hit"), {
      id: "mrg_hit",
      managed_mode: "manual",
      members: [{ provider_id: "mgp_1" }],
    });
    queryClient.setQueryData(modelGatewayKeys.routeGroup("acme", "mrg_other"), {
      id: "mrg_other",
      managed_mode: "manual",
      members: [{ provider_id: "mgp_other" }],
    });
    queryClient.setQueryData([...modelGatewayKeys.revisions("acme", "mrg_hit"), "page", ""], {
      items: [],
    });
    queryClient.setQueryData(
      [...modelGatewayKeys.revisions("acme", "mrg_hit"), "detail", "rev_1"],
      { id: "rev_1" },
    );

    await fillInput(
      user,
      screen.getByLabelText(i18n.t("modelGateway:accounts.fields.label")),
      "Key 1",
    );
    await fillInput(
      user,
      screen.getByLabelText(i18n.t("modelGateway:accounts.fields.apiKey")),
      "sk-test-1234",
    );
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));

    expect(
      queryClient.getQueryState(modelGatewayKeys.routeGroup("acme", "mrg_hit"))?.isInvalidated,
    ).toBe(true);
    expect(
      queryClient.getQueryState(modelGatewayKeys.routeGroup("acme", "mrg_other"))?.isInvalidated,
    ).toBe(false);
    expect(
      queryClient.getQueryState([...modelGatewayKeys.revisions("acme", "mrg_hit"), "page", ""])
        ?.isInvalidated,
    ).toBe(true);
    expect(
      queryClient.getQueryState([
        ...modelGatewayKeys.revisions("acme", "mrg_hit"),
        "detail",
        "rev_1",
      ])?.isInvalidated,
    ).toBe(false);
  });
});
