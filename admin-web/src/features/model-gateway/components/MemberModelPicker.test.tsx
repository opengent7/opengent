import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { createQueryClient } from "~/api/queryClient";
import { fillInput, renderWithQueryClient } from "~/test/render";
import { createCatalogQueue, EAGER_PROVIDER_LIMIT, MemberModelPicker } from "./MemberModelPicker";
import { makeGatewayProvider } from "./providerTestFixtures";

const ADMIN_WEB_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../..");

afterEach(() => vi.restoreAllMocks());

it("shows a fast model while slow catalogs are pending and limits concurrent loads", async () => {
  const providers = Array.from({ length: EAGER_PROVIDER_LIMIT }, (_, i) =>
    makeGatewayProvider({ id: String(i) }),
  );
  vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: providers } as never);
  let release!: () => void;
  const slow = new Promise<void>((resolve) => {
    release = resolve;
  });
  const fetch = vi
    .spyOn(api.modelGateway, "listModelCatalogEntries")
    .mockImplementation(async ({ path: p }) => {
      if (p.provider !== "0") await slow;
      return {
        items: [{ backend_model: "model-" + p.provider, enabled: true, protocols: ["chat"] }],
      } as never;
    });
  const add = vi.fn();
  const user = userEvent.setup();
  const { unmount } = renderWithQueryClient(
    <MemberModelPicker tenant="acme" existing={[]} onAdd={add} />,
  );
  await user.click(screen.getByRole("button"));
  try {
    await user.click(await screen.findByText("model-0"));
    expect(add).toHaveBeenCalledWith(expect.objectContaining({ provider_id: "0" }));
    expect(fetch).toHaveBeenCalledTimes(5);
    expect(screen.queryByText("model-1")).toBeNull();
    release();
    await screen.findByText(`model-${EAGER_PROVIDER_LIMIT - 1}`);
  } finally {
    release();
    unmount();
  }
});

it("keeps loaded models selectable and retries only failed providers", async () => {
  const providers = ["fast", "slow"].map((id) => makeGatewayProvider({ id }));
  vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: providers } as never);
  let failed = false;
  const fetch = vi
    .spyOn(api.modelGateway, "listModelCatalogEntries")
    .mockImplementation(async ({ path: p }) => {
      if (p.provider === "slow" && !failed) {
        failed = true;
        throw new Error("offline");
      }
      return {
        items: [{ backend_model: "model-" + p.provider, enabled: true, protocols: ["chat"] }],
      } as never;
    });
  const add = vi.fn();
  const user = userEvent.setup();
  renderWithQueryClient(<MemberModelPicker tenant="acme" existing={[]} onAdd={add} />);
  await user.click(screen.getByRole("button"));
  await user.click(await screen.findByText("model-fast"));
  expect(add).toHaveBeenCalledOnce();
  await user.click(await screen.findByRole("button", { name: /重试|Retry/ }));
  await screen.findByText("model-slow");
  expect(fetch.mock.calls.map(([arg]) => arg.path.provider)).toEqual(["fast", "slow", "slow"]);
  expect(screen.queryByRole("button", { name: /重试|Retry/ })).toBeNull();
});

describe("createCatalogQueue", () => {
  it("rejects pre-aborted and queued tasks immediately on AbortError without leaking queue slots", async () => {
    const enqueue = createCatalogQueue(2);
    const preAborted = new AbortController();
    preAborted.abort();
    const neverCalled = vi.fn(async () => "never");
    await expect(enqueue(preAborted.signal, neverCalled)).rejects.toMatchObject({
      name: "AbortError",
    });
    expect(neverCalled).not.toHaveBeenCalled();

    let release0!: () => void;
    let release1!: () => void;
    const active0 = enqueue(
      new AbortController().signal,
      () => new Promise<string>((r) => (release0 = () => r("a0"))),
    );
    const active1 = enqueue(
      new AbortController().signal,
      () => new Promise<string>((r) => (release1 = () => r("a1"))),
    );

    const queuedAc = new AbortController();
    const queuedLoad = vi.fn(async () => "queued");
    const queuedPromise = enqueue(queuedAc.signal, queuedLoad);
    const nextLoad = vi.fn(async () => "next");
    const nextPromise = enqueue(new AbortController().signal, nextLoad);

    queuedAc.abort();
    await expect(queuedPromise).rejects.toMatchObject({ name: "AbortError" });
    expect(queuedLoad).not.toHaveBeenCalled();
    expect(nextLoad).not.toHaveBeenCalled();

    release0();
    release1();
    await expect(Promise.all([active0, active1, nextPromise])).resolves.toEqual([
      "a0",
      "a1",
      "next",
    ]);
    expect(nextLoad).toHaveBeenCalledTimes(1);
  });
});

describe("MemberModelPicker scale and memoization", () => {
  it("cancels queued catalog loads immediately when the picker closes while active loads are blocked", async () => {
    const providers = Array.from({ length: 8 }, (_, i) =>
      makeGatewayProvider({ id: `q_${i}`, name: `Provider ${i}` }),
    );
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: providers } as never);
    const pendingResolvers: Array<() => void> = [];
    const fetchSpy = vi
      .spyOn(api.modelGateway, "listModelCatalogEntries")
      .mockImplementation(({ path: p }) => {
        return new Promise((resolve) => {
          pendingResolvers.push(() =>
            resolve({
              items: [{ backend_model: `m-${p.provider}`, enabled: true, protocols: ["chat"] }],
            } as never),
          );
        });
      });

    const qc = createQueryClient();
    const user = userEvent.setup();
    const { unmount } = render(
      <QueryClientProvider client={qc}>
        <MemberModelPicker tenant="acme" existing={[]} onAdd={vi.fn()} />
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole("button"));
    await waitFor(() => expect(fetchSpy).toHaveBeenCalledTimes(4));

    await user.click(screen.getByRole("button", { name: /完成|Done/ }));

    await waitFor(() => {
      const queuedFetching = ["q_4", "q_5", "q_6", "q_7"].filter((id) =>
        qc
          .getQueryCache()
          .findAll({ queryKey: ["tenant", "acme", "model-gateway", "models", id] })
          .some((q) => q.state.fetchStatus === "fetching"),
      );
      expect(queuedFetching).toEqual([]);
    });
    expect(fetchSpy).toHaveBeenCalledTimes(4);

    for (const r of pendingResolvers) r();
    unmount();
  });

  it("scopes large provider counts (25x600 models) to the active provider first page and lazily loads remaining pages on search", async () => {
    const providers = Array.from({ length: 25 }, (_, i) =>
      makeGatewayProvider({ id: `p_${i}`, name: `Provider ${i}` }),
    );
    const listProviders = vi
      .spyOn(api.modelGateway, "listProviders")
      .mockResolvedValue({ items: providers } as never);
    const listCatalog = vi
      .spyOn(api.modelGateway, "listModelCatalogEntries")
      .mockImplementation(async ({ path: p, query }) => {
        const page = query?.page_token ? Number(query.page_token) : 0;
        const items = Array.from({ length: 200 }, (_, idx) => ({
          id: `mce_${p.provider}_${page * 200 + idx}`,
          provider_id: p.provider,
          backend_model: `${p.provider}-model-${page * 200 + idx}`,
          backend_route_ref: "",
          model_slug: `${p.provider}-model-${page * 200 + idx}`,
          display_name: "",
          protocols: ["chat"],
          source: "manual",
          enabled: true,
          created_at: "",
          updated_at: "",
        }));
        return {
          items,
          next_page_token: page < 2 ? String(page + 1) : undefined,
        } as never;
      });

    const user = userEvent.setup();
    renderWithQueryClient(<MemberModelPicker tenant="acme" existing={[]} onAdd={vi.fn()} />);
    await user.click(screen.getByRole("button"));

    expect(await screen.findByText("p_0-model-0")).toBeVisible();
    expect(listProviders).toHaveBeenCalledTimes(1);
    expect(listCatalog).toHaveBeenCalledTimes(1);

    const providerSelect = screen.getByRole("combobox");
    await user.selectOptions(providerSelect, "p_12");
    expect(await screen.findByText("p_12-model-0")).toBeVisible();
    expect(listCatalog).toHaveBeenCalledTimes(2);

    const searchInput = screen.getByRole("textbox");
    await fillInput(user, searchInput, "p_12-model-599");
    expect(await screen.findByText("p_12-model-599")).toBeVisible();
    expect(listCatalog).toHaveBeenCalledTimes(4);
  });

  it("loads remaining pages automatically when page 1 only contains disabled models", async () => {
    const providers = [makeGatewayProvider({ id: "p_0", name: "Provider 0" })];
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: providers } as never);
    const listCatalog = vi
      .spyOn(api.modelGateway, "listModelCatalogEntries")
      .mockImplementation(async ({ query }) => {
        if (!query?.page_token) {
          return {
            items: [{ backend_model: "disabled-1", enabled: false, protocols: ["chat"] }],
            next_page_token: "page-2",
          } as never;
        }
        return {
          items: [{ backend_model: "enabled-on-page-2", enabled: true, protocols: ["chat"] }],
        } as never;
      });

    const user = userEvent.setup();
    renderWithQueryClient(<MemberModelPicker tenant="acme" existing={[]} onAdd={vi.fn()} />);
    await user.click(screen.getByRole("button"));

    expect(await screen.findByText("enabled-on-page-2")).toBeVisible();
    expect(listCatalog).toHaveBeenCalledTimes(2);
  });

  it("does not evict or refetch cached catalogs on 0ms close/reopen with 55 active providers", async () => {
    const providers = Array.from({ length: 55 }, (_, i) =>
      makeGatewayProvider({ id: `p_${i}`, name: `Provider ${i}` }),
    );
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: providers } as never);
    const listCatalog = vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockImplementation(
      async ({ path: p }) =>
        ({
          items: [{ backend_model: `m-${p.provider}`, enabled: true, protocols: ["chat"] }],
        }) as never,
    );

    const qc = createQueryClient();
    const user = userEvent.setup();
    const { unmount } = render(
      <QueryClientProvider client={qc}>
        <MemberModelPicker tenant="acme" existing={[]} onAdd={vi.fn()} />
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole("button"));
    expect(await screen.findByText("m-p_0")).toBeVisible();
    const callsAfterFirstOpen = listCatalog.mock.calls.length;
    expect(callsAfterFirstOpen).toBe(1);

    await user.click(screen.getByRole("button", { name: /完成|Done/ }));
    await user.click(screen.getByRole("button"));
    expect(await screen.findByText("m-p_0")).toBeVisible();
    expect(listCatalog).toHaveBeenCalledTimes(callsAfterFirstOpen);
    unmount();
  });

  it("memoizes baseOptions independently of search and existing in React Compiler output", () => {
    const adminReq = createRequire(path.join(ADMIN_WEB_DIR, "package.json"));
    const rolldownBabelEntry = adminReq.resolve("@rolldown/plugin-babel");
    const babelReq = createRequire(rolldownBabelEntry);
    const babelCore = babelReq("@babel/core") as {
      transformSync: (
        source: string,
        opts: Record<string, unknown>,
      ) => { code?: string | null } | null;
    };
    const reactCompiler = adminReq("babel-plugin-react-compiler") as unknown;
    const pickerPath = path.join(
      ADMIN_WEB_DIR,
      "src/features/model-gateway/components/MemberModelPicker.tsx",
    );
    const compiled =
      babelCore.transformSync(fs.readFileSync(pickerPath, "utf8"), {
        filename: pickerPath,
        babelrc: false,
        configFile: false,
        parserOpts: { plugins: ["typescript", "jsx"] },
        plugins: [reactCompiler],
      })?.code ?? "";

    const optionsHookStart = compiled.indexOf("function useCatalogOptions");
    const componentStart = compiled.indexOf("export function MemberModelPicker");
    expect(optionsHookStart).toBeGreaterThan(-1);
    expect(componentStart).toBeGreaterThan(optionsHookStart);
    const optionsHookCode = compiled.slice(optionsHookStart, componentStart);
    expect(optionsHookCode).toMatch(
      /if\s*\([^)]*firstPageList[^)]*open[^)]*restEntryList[^)]*restTargets[^)]*targetProviders[^)]*\)\s*\{[\s\S]*?targetProviders\.flatMap/,
    );
    expect(optionsHookCode).not.toMatch(/\bsearch\b|\bdeferredSearch\b|\bexisting\b/);
  });
});
