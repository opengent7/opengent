import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ExternalAccountsCard } from "~/features/model-gateway/components/ExternalAccountsCard";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";

afterEach(() => vi.restoreAllMocks());

const PROVIDER = makeGatewayProvider({
  id: "mgw_ext",
  plugin_key: "cliproxyapi",
  provider_kind: "external_connector",
  name: "External Gateway",
  upstream_provider: "",
  inference_base_url: "https://ext.example.com",
  inference_key_last4: "1234",
});

function renderCard(accountCount: number) {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue({
    items: [{ capability: "accounts.read", status: "supported" }],
  } as never);
  vi.spyOn(api.modelGateway, "getProviderExternalAccounts").mockResolvedValue({
    ok: true,
    checked_at: "2026-12-05T10:00:00Z",
    accounts: {
      observed_at: "2026-12-05T10:00:00Z",
      accounts: Array.from({ length: accountCount }, (_, idx) => ({
        id: `ext_${idx}`,
        label: `ext-acc-${String(idx).padStart(3, "0")}`,
        provider: "openai",
        status: "active",
      })),
    },
  } as never);
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <ExternalAccountsCard tenant="acme" provider={PROVIDER} />
    </QueryClientProvider>,
  );
}

describe("ExternalAccountsCard", () => {
  it("renders all rows directly at or below 50 accounts without vertical scroll cap", async () => {
    const { container } = renderCard(50);
    await screen.findByText("ext-acc-000");
    expect(screen.getByText("ext-acc-049")).toBeInTheDocument();
    expect(container.querySelectorAll("tbody tr")).toHaveLength(50);
    const scroller = container.querySelector('[data-slot="table-container"]') as HTMLDivElement;
    expect(scroller.className).not.toContain("max-h-96");
  });

  it("virtualizes rows above 50 accounts inside max-h-96 scroll container with sticky header", async () => {
    const { container } = renderCard(200);
    await screen.findByText("ext-acc-000");
    expect(screen.queryByText("ext-acc-199")).not.toBeInTheDocument();
    const initialRows = container.querySelectorAll("tbody tr:not([aria-hidden='true'])").length;
    expect(initialRows).toBeLessThan(35);

    const thead = container.querySelector("thead");
    expect(thead?.className).toContain("sticky");
    expect(thead?.className).toContain("top-0");

    const scroller = container.querySelector('[data-slot="table-container"]') as HTMLDivElement;
    expect(scroller.className).toContain("max-h-96");
    expect(scroller.className).toContain("overflow-y-auto");

    scroller.scrollTop = 48 * 190;
    fireEvent.scroll(scroller);

    await waitFor(() => expect(screen.getByText("ext-acc-199")).toBeInTheDocument());
    expect(screen.queryByText("ext-acc-000")).not.toBeInTheDocument();
  });

  it("resets scroll position to top when replaced by a different >50 account dataset of the same length, while preserving scroll for identical IDs", async () => {
    vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue({
      items: [{ capability: "accounts.read", status: "supported" }],
    } as never);
    const makeDataset = (prefix: string) => ({
      ok: true,
      checked_at: "2026-12-05T10:00:00Z",
      accounts: {
        observed_at: "2026-12-05T10:00:00Z",
        accounts: Array.from({ length: 80 }, (_, idx) => ({
          id: `${prefix}_${idx}`,
          label: `${prefix}-acc-${String(idx).padStart(3, "0")}`,
          provider: "openai",
          status: "active",
        })),
      },
    });
    const getAccounts = vi
      .spyOn(api.modelGateway, "getProviderExternalAccounts")
      .mockResolvedValueOnce(makeDataset("setA") as never)
      .mockResolvedValueOnce(makeDataset("setA") as never)
      .mockResolvedValueOnce(makeDataset("setB") as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={qc}>
        <ExternalAccountsCard tenant="acme" provider={PROVIDER} />
      </QueryClientProvider>,
    );

    await screen.findByText("setA-acc-000");
    const scroller = container.querySelector('[data-slot="table-container"]') as HTMLDivElement;
    scroller.scrollTop = 48 * 70;
    fireEvent.scroll(scroller);
    await waitFor(() => expect(screen.getByText("setA-acc-079")).toBeInTheDocument());

    await qc.invalidateQueries();
    await waitFor(() => expect(getAccounts).toHaveBeenCalledTimes(2));
    expect(screen.getByText("setA-acc-079")).toBeInTheDocument();

    await qc.invalidateQueries();
    await waitFor(() => expect(getAccounts).toHaveBeenCalledTimes(3));
    const nextScroller = container.querySelector('[data-slot="table-container"]') as HTMLDivElement;
    expect(nextScroller.scrollTop).toBe(0);
    expect(await screen.findByText("setB-acc-000")).toBeInTheDocument();
    expect(screen.queryByText("setB-acc-079")).not.toBeInTheDocument();
  });
});
