import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { EgressReapplyCard } from "~/features/machines/components/EgressReapplyCard";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, ...rest }: { children?: React.ReactNode }) => (
    <a {...(rest as React.AnchorHTMLAttributes<HTMLAnchorElement>)}>{children}</a>
  ),
}));

afterEach(() => vi.restoreAllMocks());

function setup() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <EgressReapplyCard tenant="acme" targetId="tgt_1" />
    </QueryClientProvider>,
  );
}

it("re-applies the rules and lists the result per instance", async () => {
  const user = userEvent.setup();
  const call = vi.spyOn(api.targets, "reapplySandboxEgress").mockResolvedValue({
    target_id: "tgt_1",
    driver: "e2b",
    supported: true,
    items: [
      { instance_id: "ins_1", name: "dev", state: "running", status: "applied" },
      { instance_id: "ins_2", name: "old", state: "hibernated", status: "not_running" },
      {
        instance_id: "ins_3",
        name: "bad",
        state: "running",
        status: "failed",
        message: "HTTP 500",
      },
    ],
  });
  setup();
  await user.click(screen.getByRole("button", { name: "重新下发" }));
  expect(await screen.findByText("已下发")).toBeVisible();
  expect(call).toHaveBeenCalledWith({
    path: { target: "tgt_1" },
    headers: { "X-OpenGent-Tenant": "acme" },
  });
  expect(screen.getByText("未运行，未更改")).toBeVisible();
  expect(screen.getByText("HTTP 500")).toBeVisible();
  expect(screen.getByText("已下发 1 个，未运行 1 个，需要重建 0 个，失败 1 个")).toBeVisible();
});

it("explains that unsupported platforms need a rebuild", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.targets, "reapplySandboxEgress").mockResolvedValue({
    target_id: "tgt_1",
    driver: "opensandbox",
    supported: false,
    items: [{ instance_id: "ins_1", name: "dev", state: "running", status: "unsupported" }],
  });
  setup();
  await user.click(screen.getByRole("button", { name: "重新下发" }));
  expect(await screen.findByText(/需要重建这些实例/)).toBeVisible();
  expect(screen.getByText("不支持，需要重建")).toBeVisible();
});

it("shows errors", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.targets, "reapplySandboxEgress").mockRejectedValue(new Error("boom"));
  setup();
  await user.click(screen.getByRole("button", { name: "重新下发" }));
  expect(await screen.findByRole("alert")).toBeVisible();
});
