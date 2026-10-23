import type { components } from "@opengent/sdk";
import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { BuilderCard } from "~/features/machines/components/BuilderCard";

type Target = components["schemas"]["Target"];

const target = (over: Partial<Target> = {}): Target =>
  ({
    id: "tgt_1",
    name: "builder-1",
    type: "docker",
    visibility: "tenant",
    project_ids: [],
    min_sandbox_level: "gvisor",
    labels: {},
    status: "ready",
    nodes_total: 1,
    nodes_ready: 1,
    role: "instances",
    build_enabled: false,
    created_at: "2026-10-23T08:00:00Z",
    ...over,
  }) as Target;

afterEach(() => vi.restoreAllMocks());

function setup(t: Target, pool: boolean, tenant = pool ? "platform-pool" : "acme") {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <BuilderCard tenant={tenant} target={t} pool={pool} />
    </QueryClientProvider>,
  );
}

it("sets a pool Docker machine's role to builder", async () => {
  const user = userEvent.setup();
  const update = vi.spyOn(api.targets, "update").mockResolvedValue(target({ role: "builder" }));
  setup(target(), true);
  const save = screen.getByRole("button", { name: "保存" });
  expect(save).toBeDisabled();
  await user.click(screen.getByRole("button", { name: "构建机" }));
  expect(screen.getByText("只执行构建；机器上仍有实例时不能切换。")).toBeVisible();
  await user.click(save);
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { target: "tgt_1" },
      headers: { "X-OpenGent-Tenant": "platform-pool" },
      body: { role: "builder" },
    }),
  );
});

it("explains INVALID_STATE when instances remain on the machine", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.targets, "update").mockRejectedValue(
    new OpenGentApiError(409, "INVALID_STATE", "x"),
  );
  setup(target(), true);
  await user.click(screen.getByRole("button", { name: "构建机" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  expect(
    await screen.findByText("机器上仍有实例，迁移或删除后再设为构建机。", { selector: "p" }),
  ).toBeVisible();
});

it("toggles build_enabled on a tenant Docker machine", async () => {
  const user = userEvent.setup();
  const update = vi.spyOn(api.targets, "update").mockResolvedValue(target({ build_enabled: true }));
  setup(target(), false);
  expect(screen.queryByRole("button", { name: "构建机" })).not.toBeInTheDocument();
  await user.click(screen.getByRole("switch", { name: "兼作本租户的构建机" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { target: "tgt_1" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { build_enabled: true },
    }),
  );
});

it("sets a pool Kubernetes cluster's role to builder and explains the operator setup", async () => {
  const user = userEvent.setup();
  const update = vi
    .spyOn(api.targets, "update")
    .mockResolvedValue(target({ type: "kubernetes", role: "builder" }));
  setup(target({ type: "kubernetes", name: "k3s-builder" }), true);
  expect(screen.getByText(/builds\.enabled=true/)).toBeVisible();
  await user.click(screen.getByRole("button", { name: "构建机" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { target: "tgt_1" },
      headers: { "X-OpenGent-Tenant": "platform-pool" },
      body: { role: "builder" },
    }),
  );
});

it("does not show the Kubernetes hint for Docker machines", () => {
  setup(target(), true);
  expect(screen.queryByText(/builds\.enabled=true/)).not.toBeInTheDocument();
});
