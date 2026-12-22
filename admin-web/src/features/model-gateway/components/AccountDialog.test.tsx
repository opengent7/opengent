import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  AccountDialog,
  isValidServiceTokenJson,
} from "~/features/model-gateway/components/AccountDialog";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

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

    await user.type(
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
});
