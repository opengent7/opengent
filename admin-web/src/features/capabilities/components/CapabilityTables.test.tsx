import type { components } from "@opengent/sdk";
import { MutationObserver as TanStackMutationObserver } from "@tanstack/react-query";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import * as access from "~/features/access/useCan";
import { capKeys } from "~/features/capabilities/api";
import { McpTable, SkillsTable } from "~/features/capabilities/components/CapabilityTables";
import { ModeSelect } from "~/features/capabilities/components/ModeSelect";
import { createTestQueryClient, renderWithQueryClient } from "~/test/render";

type Skill = components["schemas"]["Skill"];
type Mcp = components["schemas"]["McpServer"];

vi.mock("~/features/access/useCan", () => ({
  useCan: vi.fn(() => true),
}));

afterEach(() => {
  vi.restoreAllMocks();
  vi.mocked(access.useCan).mockReset().mockReturnValue(true);
});

function makeSkills(count: number): Skill[] {
  return Array.from({ length: count }, (_, i) => ({
    id: `skl_${i}`,
    scope: "tenant",
    name: `skill-${String(i).padStart(3, "0")}`,
    description: `Skill ${i}`,
    applicable_agents: [],
    status: "active",
    mode: "default",
    current_version: 1,
    created_by: "usr_1",
    created_at: "2026-12-06T00:00:00Z",
    updated_at: "2026-12-06T00:00:00Z",
  }));
}

describe("CapabilityTables deferred overlays and lifted mutations", () => {
  it("mounts only 3 table-level MutationObservers and zero per-row Base UI overlays for 50 rows", () => {
    let activeObservers = 0;
    const proto = TanStackMutationObserver.prototype;
    const origSub = proto.subscribe;
    vi.spyOn(proto, "subscribe").mockImplementation(function (
      this: TanStackMutationObserver<unknown, unknown, unknown, unknown>,
      listener,
    ) {
      activeObservers += 1;
      const unsub = origSub.call(this, listener);
      return () => {
        activeObservers -= 1;
        unsub();
      };
    });

    const skills = makeSkills(50);
    const client = createTestQueryClient();
    client.setQueryData(capKeys.list("acme", "skill"), { items: skills });
    vi.spyOn(api.skills, "list").mockResolvedValue({ items: skills });

    const { container } = renderWithQueryClient(<SkillsTable tenant="acme" />, { client });
    expect(container.querySelectorAll("tbody tr")).toHaveLength(50);
    expect(activeObservers).toBe(3);
    expect(container.querySelectorAll('tbody [data-slot="select-trigger"]')).toHaveLength(0);
    expect(container.querySelectorAll('tbody [data-slot="dropdown-menu-trigger"]')).toHaveLength(0);
    expect(document.querySelectorAll('[role="alertdialog"]')).toHaveLength(0);
  });

  it("activates deferred ModeSelect on click or keyboard and submits assignment via table-level mutation", async () => {
    const user = userEvent.setup();
    const skills = makeSkills(2);
    const client = createTestQueryClient();
    client.setQueryData(capKeys.list("acme", "skill"), { items: skills });
    vi.spyOn(api.skills, "list").mockResolvedValue({ items: skills });
    const setAssignment = vi
      .spyOn(api.capabilities, "setAssignment")
      .mockResolvedValue(undefined as never);

    renderWithQueryClient(<SkillsTable tenant="acme" />, { client });

    const firstTrigger = screen.getByRole("combobox", { name: /skill-000/ });
    expect(firstTrigger).toHaveAttribute("aria-expanded", "false");
    await user.click(firstTrigger);
    await user.click(await screen.findByRole("option", { name: /可选|Optional/ }));
    await waitFor(() => expect(setAssignment).toHaveBeenCalledTimes(1));
    expect(setAssignment).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: {
        capability_type: "skill",
        capability_id: "skl_0",
        mode: "optional",
        project_id: undefined,
      },
    });

    const secondTrigger = screen.getByRole("combobox", { name: /skill-001/ });
    secondTrigger.focus();
    await user.keyboard("{ArrowDown}");
    await user.click(await screen.findByRole("option", { name: /可选|Optional/ }));
    await waitFor(() => expect(setAssignment).toHaveBeenCalledTimes(2));
  });

  it("activates deferred CapabilityMenu via click and shares one ConfirmDialog for delete and block", async () => {
    const user = userEvent.setup();
    const skills = makeSkills(2);
    const client = createTestQueryClient();
    client.setQueryData(capKeys.list("acme", "skill"), { items: skills });
    vi.spyOn(api.skills, "list").mockResolvedValue({ items: skills });
    const updateSkill = vi.spyOn(api.skills, "update").mockResolvedValue(skills[0]!);
    const deleteSkill = vi.spyOn(api.skills, "delete").mockResolvedValue(undefined as never);

    renderWithQueryClient(<SkillsTable tenant="acme" />, { client });

    const row0 = screen.getByRole("row", { name: /skill-000/ });
    await user.click(within(row0).getByRole("button", { name: /skill-000/ }));
    await user.click(await screen.findByRole("menuitem", { name: /停用|Disable/ }));
    await waitFor(() => expect(updateSkill).toHaveBeenCalledTimes(1));
    expect(updateSkill).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { skill: "skl_0" },
      body: { status: "disabled" },
    });

    const row1 = screen.getByRole("row", { name: /skill-001/ });
    await user.click(within(row1).getByRole("button", { name: /skill-001/ }));
    await user.click(await screen.findByRole("menuitem", { name: /删除|Delete/ }));
    await user.click(await screen.findByRole("button", { name: /^删除$|^Delete$/ }));
    await waitFor(() => expect(deleteSkill).toHaveBeenCalledTimes(1));
    expect(deleteSkill).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { skill: "skl_1" },
    });
  });

  it("supports standalone ModeSelect without a table-level handler", async () => {
    const user = userEvent.setup();
    const setAssignment = vi
      .spyOn(api.capabilities, "setAssignment")
      .mockResolvedValue(undefined as never);

    renderWithQueryClient(
      <ModeSelect
        tenant="acme"
        kind="skill"
        id="skl_standalone"
        name="standalone"
        value="default"
        options={["default", "optional"]}
      />,
    );

    await user.click(screen.getByRole("combobox", { name: /standalone/ }));
    await user.click(await screen.findByRole("option", { name: /可选|Optional/ }));
    await waitFor(() => expect(setAssignment).toHaveBeenCalledTimes(1));
  });

  it("virtualizes large MCP scan finding lists with useRowWindow", async () => {
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      const findings = Array.from({ length: 5000 }, (_, i) => ({
        rule_id: `RULE_${i}`,
        severity: i % 2 === 0 ? ("high" as const) : ("medium" as const),
        category: "execution" as const,
        path: `src/file_${i}.ts`,
        line: i + 1,
        message: `Finding message ${i}`,
      }));
      const mcp: Mcp = {
        id: "mcp_scan",
        scope: "tenant",
        name: "scanner-mcp",
        description: "Stdio scanner",
        kind: "stdio",
        stdio: { command: "npx", args: ["-y", "scanner"] },
        applicable_agents: [],
        status: "active",
        mode: "default",
        config_version: 1,
        scan_status: "high",
        scan_report: { status: "high", score: 92, findings },
        created_by: "usr_1",
        created_at: "2026-12-06T00:00:00Z",
        updated_at: "2026-12-06T00:00:00Z",
      };
      const client = createTestQueryClient();
      client.setQueryData(capKeys.list("acme", "mcp"), { items: [mcp] });
      vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [mcp] });

      renderWithQueryClient(<McpTable tenant="acme" />, { client });
      fireEvent.click(screen.getByRole("button", { name: /\(5000\)/ }));

      const dialog = await screen.findByRole("dialog");
      expect(within(dialog).getByText("RULE_0")).toBeVisible();
      expect(within(dialog).queryByText("RULE_2500")).toBeNull();
      expect(dialog.querySelectorAll("*").length).toBeLessThan(300);

      const scroller = dialog.querySelector<HTMLElement>(".max-h-72.overflow-y-auto")!;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 288 });
      act(() => {
        scroller.scrollTop = 2500 * 76;
        fireEvent.scroll(scroller);
      });
      expect(within(dialog).getByText("RULE_2500")).toBeVisible();
      expect(within(dialog).queryByText("RULE_0")).toBeNull();
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });
});
