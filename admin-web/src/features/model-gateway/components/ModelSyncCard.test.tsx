import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import type { UpstreamModel } from "~/features/model-gateway/api";
import { ModelSyncCard } from "~/features/model-gateway/components/ModelSyncCard";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

const NOW = "2026-12-10T08:00:00Z";
const PROVIDER = makeGatewayProvider({
  id: "mgw_sync",
  name: "Sync Provider",
  chat_base_url: "https://api.example.com/v1",
});

function makeModels(count: number): UpstreamModel[] {
  return Array.from({ length: count }, (_, i) => ({
    id: `model-${String(i).padStart(4, "0")}`,
    display_name: `Model ${i}`,
    context_tokens: 128_000,
  }));
}

function mockSyncResponse(addable: UpstreamModel[]) {
  return vi.spyOn(api.modelGateway, "getProviderModelSync").mockResolvedValue({
    last_synced_at: NOW,
    result: "ok",
    models_checked_at: NOW,
    addable,
    truncated: false,
  } as never);
}

describe("ModelSyncCard virtualization and bounded batch add", () => {
  it("renders 50 addable models without virtualization at threshold", async () => {
    mockSyncResponse(makeModels(50));
    renderWithQueryClient(<ModelSyncCard tenant="acme" provider={PROVIDER} onAdd={vi.fn()} />);

    const list = await screen.findByRole("list", { name: "上游有、目录中没有的模型" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(50);
    expect(list.querySelector('[data-slot="list-spacer"]')).toBeNull();
  });

  it("virtualizes 1,500 addable models, updates window on scroll, and toggles selection", async () => {
    const user = userEvent.setup();
    const onAdd = vi.fn();
    mockSyncResponse(makeModels(1500));
    renderWithQueryClient(<ModelSyncCard tenant="acme" provider={PROVIDER} onAdd={onAdd} />);

    const list = await screen.findByRole("list", { name: "上游有、目录中没有的模型" });
    expect(within(list).getAllByRole("listitem").length).toBeLessThan(30);
    expect(list.querySelector('[data-slot="list-spacer"]')).not.toBeNull();
    expect(within(list).getByText("model-0000")).toBeInTheDocument();
    expect(within(list).queryByText("model-1499")).not.toBeInTheDocument();

    await user.click(within(list).getByRole("checkbox", { name: "model-0000" }));
    expect(screen.getByRole("button", { name: /添加已选（1）/ })).toBeInTheDocument();

    await user.click(within(list).getByRole("button", { name: "添加 model-0000 到模型目录" }));
    expect(onAdd).toHaveBeenCalledWith(expect.objectContaining({ id: "model-0000" }));

    list.scrollTop = 750 * 48;
    fireEvent.scroll(list);
    await waitFor(() => expect(within(list).getByText("model-0750")).toBeInTheDocument());
    expect(within(list).queryByText("model-0000")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "全选" }));
    expect(screen.getByRole("button", { name: /添加已选（1500）/ })).toBeInTheDocument();
  });

  it("uses measured heights for wrapped list items and preserves bottom scroll position", async () => {
    const total = 100;
    mockSyncResponse(makeModels(total));
    renderWithQueryClient(<ModelSyncCard tenant="acme" provider={PROVIDER} onAdd={vi.fn()} />);

    const list = await screen.findByRole("list", { name: "上游有、目录中没有的模型" });
    const viewportHeight = 256;
    Object.defineProperty(list, "clientHeight", { value: viewportHeight, configurable: true });

    const initialItems = list.querySelectorAll<HTMLElement>("[data-virtual-index]");
    const initialCount = initialItems.length;
    for (const item of initialItems) {
      vi.spyOn(item, "getBoundingClientRect").mockReturnValue({ height: 96 } as DOMRect);
    }
    fireEvent.scroll(list);

    await waitFor(() =>
      expect(list.querySelectorAll("[data-virtual-index]").length).toBeLessThan(initialCount),
    );

    const totalHeight = initialCount * 96 + (total - initialCount) * 48;
    const physicalBottom = totalHeight - viewportHeight;
    list.scrollTop = physicalBottom;
    fireEvent.scroll(list);

    await waitFor(() => expect(within(list).getByText("model-0099")).toBeInTheDocument());
    expect(list.scrollTop).toBe(physicalBottom);
    expect(list.querySelector('li[data-slot="list-spacer"]:last-child')).toBeNull();
  });

  it("caps batch add concurrency at 6 and processes every model", async () => {
    const user = userEvent.setup();
    mockSyncResponse(makeModels(24));
    const toastSpy = vi.spyOn(toast, "add");
    let inflight = 0;
    let peakInflight = 0;
    const seenIds: string[] = [];
    const resolvers: (() => void)[] = [];

    vi.spyOn(api.modelGateway, "createModelCatalogEntry").mockImplementation(
      (req) =>
        new Promise((resolve) => {
          inflight++;
          if (inflight > peakInflight) peakInflight = inflight;
          seenIds.push(req.body.backend_model);
          resolvers.push(() => {
            inflight--;
            resolve({} as never);
          });
        }),
    );

    renderWithQueryClient(<ModelSyncCard tenant="acme" provider={PROVIDER} onAdd={vi.fn()} />);
    await screen.findByRole("list", { name: "上游有、目录中没有的模型" });

    await user.click(screen.getByRole("button", { name: "全选" }));
    await user.click(screen.getByRole("button", { name: /添加已选（24）/ }));

    await waitFor(() => expect(resolvers.length).toBe(6));
    expect(peakInflight).toBe(6);

    while (seenIds.length < 24 || resolvers.length > 0) {
      const next = resolvers.shift();
      if (next) next();
      await Promise.resolve();
      await new Promise((r) => setTimeout(r, 0));
    }

    await waitFor(() =>
      expect(toastSpy).toHaveBeenCalledWith(
        expect.objectContaining({ type: "success", title: expect.stringContaining("24") }),
      ),
    );
    expect(peakInflight).toBe(6);
    expect(seenIds).toHaveLength(24);
  });

  it("reports partial failures without aborting remaining batch items and reports error when all fail", async () => {
    const user = userEvent.setup();
    mockSyncResponse(makeModels(10));
    const toastSpy = vi.spyOn(toast, "add");

    const createSpy = vi
      .spyOn(api.modelGateway, "createModelCatalogEntry")
      .mockImplementation(async (req) => {
        if (
          req.body.backend_model === "model-0001" ||
          req.body.backend_model === "model-0005" ||
          req.body.backend_model === "model-0009"
        ) {
          throw new Error("boom");
        }
        return {} as never;
      });

    renderWithQueryClient(<ModelSyncCard tenant="acme" provider={PROVIDER} onAdd={vi.fn()} />);
    await screen.findByRole("list", { name: "上游有、目录中没有的模型" });

    await user.click(screen.getByRole("button", { name: "全选" }));
    await user.click(screen.getByRole("button", { name: /添加已选（10）/ }));

    await waitFor(() =>
      expect(toastSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          type: "warning",
          title: expect.stringMatching(/7.*3/),
          description: expect.stringContaining("model-0001"),
        }),
      ),
    );
    const failureAlert = await screen.findByTestId("model-sync-batch-failures");
    expect(failureAlert).toHaveTextContent("model-0001");
    expect(failureAlert).toHaveTextContent("model-0005");
    expect(failureAlert).toHaveTextContent("model-0009");
    expect(failureAlert).toHaveTextContent("boom");
    expect(createSpy).toHaveBeenCalledTimes(10);

    createSpy.mockRejectedValue(new Error("all failed"));
    await user.click(screen.getByRole("button", { name: "全选" }));
    await user.click(screen.getByRole("button", { name: /添加已选（10）/ }));

    await waitFor(() =>
      expect(toastSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          type: "error",
          title: expect.stringMatching(/0.*10/),
          description: expect.stringContaining("all failed"),
        }),
      ),
    );
  });

  it("renders nothing when provider.fetch_models is false", () => {
    const syncSpy = vi.spyOn(api.modelGateway, "getProviderModelSync");
    const { container } = renderWithQueryClient(
      <ModelSyncCard
        tenant="acme"
        provider={{ ...PROVIDER, fetch_models: false }}
        onAdd={vi.fn()}
      />,
    );
    expect(container.firstChild).toBeNull();
    expect(syncSpy).not.toHaveBeenCalled();
  });
});
