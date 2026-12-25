import type { components } from "@opengent/sdk";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { TargetsPage } from "~/features/machines/components/TargetsPage";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
}));
vi.mock("~/features/access/useCan", () => ({ useCan: () => true }));

type Target = components["schemas"]["Target"];

const SANDBOX_TARGET = {
  id: "tgt_sb",
  name: "sandbox-1",
  type: "sandbox",
  visibility: "tenant",
  project_ids: [],
  min_sandbox_level: "standard",
  labels: {},
  status: "ready",
  nodes_total: 1,
  nodes_ready: 1,
  created_at: "2026-12-01T00:00:00Z",
  sandbox: { driver: "e2b", mode: "cloud" },
} as unknown as Target;

const DOCKER_TARGET = {
  id: "tgt_dk",
  name: "docker-1",
  type: "docker",
  visibility: "tenant",
  project_ids: [],
  min_sandbox_level: "standard",
  labels: {},
  status: "ready",
  nodes_total: 1,
  nodes_ready: 1,
  created_at: "2026-12-01T00:00:00Z",
} as unknown as Target;

beforeEach(() => {
  vi.spyOn(api.targets, "list").mockResolvedValue({ items: [SANDBOX_TARGET, DOCKER_TARGET] });
  vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [{ driver: "e2b", display_name: "E2B", hosting: ["cloud"] }],
  } as never);
});

afterEach(() => vi.restoreAllMocks());

describe("TargetsPage controlled URL filters", () => {
  it("clears driver atomically when switching from sandbox+driver to docker", async () => {
    const onSearchChange = vi.fn();
    const user = userEvent.setup();
    renderWithQueryClient(
      <TargetsPage
        tenant="acme"
        search={{ type: "sandbox", driver: "e2b" }}
        onSearchChange={onSearchChange}
      />,
    );

    await screen.findByText("sandbox-1");
    await user.click(screen.getByRole("combobox", { name: i18n.t("machines:fields.type") }));
    await user.click(await screen.findByRole("option", { name: i18n.t("machines:types.docker") }));

    expect(onSearchChange).toHaveBeenCalledTimes(1);
    expect(onSearchChange).toHaveBeenCalledWith({
      q: undefined,
      type: "docker",
      driver: undefined,
    });
  });

  it("ignores stale driver param when rendered with a non-sandbox type", async () => {
    renderWithQueryClient(<TargetsPage tenant="acme" search={{ type: "docker", driver: "e2b" }} />);
    expect(await screen.findByText("docker-1")).toBeVisible();
    expect(screen.queryByText("sandbox-1")).toBeNull();
  });

  it("resets q, type, and driver in a single atomic update", async () => {
    const onSearchChange = vi.fn();
    const user = userEvent.setup();
    renderWithQueryClient(
      <TargetsPage
        tenant="acme"
        search={{ q: "missing", type: "sandbox", driver: "e2b" }}
        onSearchChange={onSearchChange}
      />,
    );

    await user.click(
      await screen.findByRole("button", { name: i18n.t("common:actions.resetFilters") }),
    );
    expect(onSearchChange).toHaveBeenCalledTimes(1);
    expect(onSearchChange).toHaveBeenCalledWith({
      q: undefined,
      type: undefined,
      driver: undefined,
    });
  });
});
