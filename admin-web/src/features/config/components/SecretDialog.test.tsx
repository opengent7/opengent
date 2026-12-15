import type { components } from "@opengent/sdk";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { SecretDialog } from "~/features/config/components/SecretDialog";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

describe("SecretDialog direct-injection risk disclosure", () => {
  it("shows readability risk notice for env and file secrets and hides it for api_key", async () => {
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      security_policy: {
        min_sandbox_level: "standard",
        allow_member_capabilities: true,
        instance_model_gateway: false,
      },
    } as components["schemas"]["Tenant"]);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });

    const user = userEvent.setup();
    renderWithQueryClient(
      <SecretDialog tenant="acme" scope="tenant" initial={null} onClose={vi.fn()} />,
    );

    expect(screen.getByTestId("secret-direct-injection-warning")).toBeVisible();
    expect(screen.getByText(i18n.t("config:secrets.directInjectionRiskTitle"))).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("config:secrets.types.file") }));
    expect(screen.getByTestId("secret-direct-injection-warning")).toBeVisible();

    const apiKeyBtn = await screen.findByRole("button", {
      name: i18n.t("config:secrets.types.api_key"),
    });
    await user.click(apiKeyBtn);
    expect(screen.queryByTestId("secret-direct-injection-warning")).toBeNull();
  });
});
