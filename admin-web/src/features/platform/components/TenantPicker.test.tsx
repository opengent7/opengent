import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { TenantPicker } from "~/features/platform/components/TenantPicker";

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView ??= () => {};
});

afterEach(() => vi.restoreAllMocks());

describe("TenantPicker closed-popover deferral", () => {
  it("does not query tenants while closed and fetches on popover open", async () => {
    const user = userEvent.setup();
    const listTenants = vi.spyOn(api.tenants, "list").mockResolvedValue({
      items: [
        { id: "tnt_1", slug: "acme", name: "Acme Corp", status: "active" },
        { id: "tnt_2", slug: "globex", name: "Globex Inc", status: "active" },
      ],
    } as never);
    const onChange = vi.fn();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={qc}>
        <TenantPicker label="租户" placeholder="选择租户" allLabel="全部租户" onChange={onChange} />
      </QueryClientProvider>,
    );

    const trigger = screen.getByRole("combobox", { name: "租户" });
    expect(trigger).toBeVisible();
    expect(listTenants).not.toHaveBeenCalled();

    await user.click(trigger);
    await waitFor(() => expect(listTenants).toHaveBeenCalledTimes(1));
    await user.click(await screen.findByRole("option", { name: "Globex Inc" }));
    expect(onChange).toHaveBeenCalledWith("tnt_2");
  });

  it("resolves a pre-selected tenant ID label via useTenantNames without firing broad list search while closed", async () => {
    const listTenants = vi.spyOn(api.tenants, "list").mockResolvedValue({
      items: [{ id: "tnt_1", slug: "acme", name: "Acme Corp", status: "active" }],
    } as never);
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={qc}>
        <TenantPicker label="租户" placeholder="选择租户" value="tnt_1" onChange={vi.fn()} />
      </QueryClientProvider>,
    );

    await waitFor(() =>
      expect(listTenants).toHaveBeenCalledWith(
        expect.objectContaining({ query: expect.objectContaining({ id: ["tnt_1"] }) }),
      ),
    );
    expect(listTenants).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(screen.getByRole("combobox")).toHaveTextContent("Acme Corp"));
  });

  it("retries failed tenant search cleanly when the popover is reopened", async () => {
    const user = userEvent.setup();
    const listTenants = vi
      .spyOn(api.tenants, "list")
      .mockRejectedValueOnce(new Error("search down"))
      .mockResolvedValueOnce({
        items: [{ id: "tnt_2", slug: "globex", name: "Globex Inc", status: "active" }],
      } as never);
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    });

    render(
      <QueryClientProvider client={qc}>
        <TenantPicker label="租户" placeholder="选择租户" onChange={vi.fn()} />
      </QueryClientProvider>,
    );

    const trigger = screen.getByRole("combobox", { name: "租户" });
    await user.click(trigger);
    await waitFor(() => expect(listTenants).toHaveBeenCalledTimes(1));
    await user.keyboard("{Escape}");

    await user.click(trigger);
    await waitFor(() => expect(listTenants).toHaveBeenCalledTimes(2));
    expect(await screen.findByRole("option", { name: "Globex Inc" })).toBeVisible();
  });
});
