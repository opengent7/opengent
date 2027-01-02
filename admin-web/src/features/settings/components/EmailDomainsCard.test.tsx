import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { domainsPageQuery } from "~/features/settings/api";
import { EmailDomainsCard } from "~/features/settings/components/EmailDomainsCard";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

type Domain = components["schemas"]["TenantDomain"];

function makeDomain(index: number): Domain {
  return {
    id: `dom_${index}`,
    tenant_id: "tnt_acme",
    domain: `dept-${index}.example.com`,
    verification_token: `tok_${index}`,
    status: index % 2 === 0 ? "verified" : "pending",
    txt_record_name: `_opengent.dept-${index}.example.com`,
    txt_record_value: `og-verify-${index}`,
    auto_join: false,
    require_sso: false,
    created_by: "usr_1",
    created_at: "2026-10-01T00:00:00Z",
    updated_at: "2026-10-01T00:00:00Z",
  };
}

afterEach(() => {
  sessionStorage.clear();
  vi.restoreAllMocks();
});

describe("EmailDomainsCard", () => {
  it("uses cursor-paginated domainsPageQuery with page_size 25, bounded gcTime, and Prev/Next navigation", async () => {
    const opts = domainsPageQuery("tnt_acme");
    expect(opts.gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(opts.placeholderData).toBeTypeOf("function");

    const page1 = Array.from({ length: 25 }, (_, i) => makeDomain(i));
    const page2 = [makeDomain(25), makeDomain(26)];

    const listSpy = vi.spyOn(api.domains, "listTenant").mockImplementation(async (args) => {
      if (args?.query?.page_token === "cursor_2") {
        return { items: page2 } as never;
      }
      return { items: page1, next_page_token: "cursor_2" } as never;
    });
    vi.spyOn(api.tenants, "getSSO").mockResolvedValue({ enabled: true } as never);

    const user = userEvent.setup();
    renderWithQueryClient(<EmailDomainsCard tenantId="tnt_acme" tenantSlug="acme" />);

    expect(await screen.findByText("dept-0.example.com")).toBeVisible();
    expect(screen.queryByText("dept-25.example.com")).toBeNull();
    expect(listSpy).toHaveBeenCalledTimes(1);
    expect(listSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        headers: { "X-OpenGent-Tenant": "tnt_acme" },
        query: { page_size: 25, page_token: undefined },
      }),
    );

    const prevBtn = screen.getByRole("button", { name: i18n.t("common:table.prev") });
    const nextBtn = screen.getByRole("button", { name: i18n.t("common:table.next") });
    expect(prevBtn).toBeDisabled();
    expect(nextBtn).toBeEnabled();

    await user.click(nextBtn);
    expect(await screen.findByText("dept-25.example.com")).toBeVisible();
    expect(listSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        query: { page_size: 25, page_token: "cursor_2" },
      }),
    );
    expect(screen.getByRole("button", { name: i18n.t("common:table.prev") })).toBeEnabled();
    expect(screen.getByRole("button", { name: i18n.t("common:table.next") })).toBeDisabled();

    await user.click(screen.getByRole("button", { name: i18n.t("common:table.prev") }));
    expect(await screen.findByText("dept-0.example.com")).toBeVisible();
  });

  it("steps back cleanly when deleting the last domain on a later page", async () => {
    const page1 = [makeDomain(0)];
    let page2 = [makeDomain(1)];

    vi.spyOn(api.domains, "listTenant").mockImplementation(async (args) => {
      if (args?.query?.page_token === "cursor_2") {
        return { items: page2 } as never;
      }
      return {
        items: page1,
        next_page_token: page2.length > 0 ? "cursor_2" : undefined,
      } as never;
    });
    vi.spyOn(api.tenants, "getSSO").mockResolvedValue({ enabled: true } as never);
    const deleteSpy = vi.spyOn(api.domains, "deleteTenant").mockImplementation(async () => {
      page2 = [];
      return undefined as never;
    });

    const user = userEvent.setup();
    renderWithQueryClient(<EmailDomainsCard tenantId="tnt_acme" tenantSlug="acme" />);

    expect(await screen.findByText("dept-0.example.com")).toBeVisible();
    await user.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));
    expect(await screen.findByText("dept-1.example.com")).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.delete") }));
    const confirmBtns = screen.getAllByRole("button", { name: i18n.t("common:actions.delete") });
    await user.click(confirmBtns.at(-1)!);

    await waitFor(() => expect(deleteSpy).toHaveBeenCalledTimes(1));
    expect(await screen.findByText("dept-0.example.com")).toBeVisible();
    expect(screen.queryByText(i18n.t("settings:domains.empty"))).toBeNull();
  });

  it("adds a domain via isolated AddDomainForm and clears input after submit", async () => {
    vi.spyOn(api.domains, "listTenant").mockResolvedValue({ items: [makeDomain(0)] } as never);
    vi.spyOn(api.tenants, "getSSO").mockResolvedValue({ enabled: true } as never);
    const createSpy = vi
      .spyOn(api.domains, "createTenant")
      .mockResolvedValue(makeDomain(99) as never);

    const user = userEvent.setup();
    renderWithQueryClient(<EmailDomainsCard tenantId="tnt_acme" tenantSlug="acme" />);

    const input = await screen.findByLabelText(i18n.t("settings:domains.domain"));
    await fillInput(user, input, "NEW.EXAMPLE.ORG");
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.add") }));

    await waitFor(() =>
      expect(createSpy).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "tnt_acme" },
        body: { domain: "new.example.org" },
      }),
    );
    expect(input).toHaveValue("");
  });

  it("collapses DNS TXT records for verified domains, renders description once, and disables auto_join when SSO is disabled", async () => {
    vi.spyOn(api.domains, "listTenant").mockResolvedValue({
      items: [makeDomain(0), makeDomain(1)],
    } as never);
    vi.spyOn(api.tenants, "getSSO").mockResolvedValue({ enabled: false } as never);

    renderWithQueryClient(<EmailDomainsCard tenantId="tnt_acme" tenantSlug="acme" />);

    expect(await screen.findByText("dept-0.example.com")).toBeVisible();
    expect(screen.getAllByText(i18n.t("settings:domains.description"))).toHaveLength(1);
    expect(screen.getByTestId("domains-sso-disabled-alert")).toBeVisible();

    expect(screen.queryByDisplayValue("_opengent.dept-0.example.com")).toBeNull();
    expect(screen.getByDisplayValue("_opengent.dept-1.example.com")).toBeVisible();

    const verifiedAutoJoin = screen.getAllByRole("switch", {
      name: i18n.t("settings:domains.autoJoin"),
    })[0]!;
    expect(verifiedAutoJoin).toHaveAttribute("aria-disabled", "true");
  });
});
