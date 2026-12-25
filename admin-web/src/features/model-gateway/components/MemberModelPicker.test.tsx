import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { it, expect, vi, afterEach } from "vite-plus/test";
import { api } from "~/api/client";
import { renderWithQueryClient } from "~/test/render";
import { makeGatewayProvider } from "./providerTestFixtures";
import { MemberModelPicker } from "./MemberModelPicker";

afterEach(() => vi.restoreAllMocks());

it("shows a fast model while slow catalogs are pending and limits concurrent loads", async () => {
  const providers = Array.from({ length: 20 }, (_, i) => makeGatewayProvider({ id: String(i) }));
  vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: providers } as never);
  let release!: () => void;
  const slow = new Promise<void>((resolve) => {
    release = resolve;
  });
  const fetch = vi
    .spyOn(api.modelGateway, "listModelCatalogEntries")
    .mockImplementation(async ({ path }) => {
      if (path.provider !== "0") await slow;
      return {
        items: [{ backend_model: "model-" + path.provider, enabled: true, protocols: ["chat"] }],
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
    await screen.findByText("model-19");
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
    .mockImplementation(async ({ path }) => {
      if (path.provider === "slow" && !failed) {
        failed = true;
        throw new Error("offline");
      }
      return {
        items: [{ backend_model: "model-" + path.provider, enabled: true, protocols: ["chat"] }],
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
