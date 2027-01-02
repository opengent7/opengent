import type { components } from "@opengent/sdk";
import { MutationObserver as TanStackMutationObserver } from "@tanstack/react-query";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import * as access from "~/features/access/useCan";
import { capKeys } from "~/features/capabilities/api";
import { CapabilityMenu } from "~/features/capabilities/components/CapabilityMenu";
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

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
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

  it("activates deferred ModeSelect on click or keyboard and keeps it disabled until stalled refetch completes", async () => {
    const user = userEvent.setup();
    const skills = makeSkills(2);
    const refreshedSkills: Skill[] = [{ ...skills[0]!, mode: "optional" }, skills[1]!];
    const refetchDef = deferred<{ items: Skill[] }>();
    const client = createTestQueryClient();
    client.setQueryData(capKeys.list("acme", "skill"), { items: skills });
    vi.spyOn(api.skills, "list").mockImplementation(() => refetchDef.promise);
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

    await waitFor(() => expect(screen.getByRole("combobox", { name: /skill-000/ })).toBeDisabled());

    refetchDef.resolve({ items: refreshedSkills });
    await waitFor(() => expect(screen.getByRole("combobox", { name: /skill-000/ })).toBeEnabled());

    const secondTrigger = screen.getByRole("combobox", { name: /skill-001/ });
    secondTrigger.focus();
    await user.keyboard("{ArrowDown}");
    await user.click(await screen.findByRole("option", { name: /可选|Optional/ }));
    await waitFor(() => expect(setAssignment).toHaveBeenCalledTimes(2));
  });

  it("tracks concurrent out-of-order ModeSelect mutations per row without premature re-enable", async () => {
    const user = userEvent.setup();
    const skills = makeSkills(2);
    const reqA = deferred<unknown>();
    const reqB = deferred<unknown>();
    const client = createTestQueryClient();
    client.setQueryData(capKeys.list("acme", "skill"), { items: skills });
    vi.spyOn(api.skills, "list").mockResolvedValue({ items: skills });
    vi.spyOn(api.capabilities, "setAssignment").mockImplementation(({ body }) => {
      if (body.capability_id === "skl_0") return reqA.promise as never;
      return reqB.promise as never;
    });

    renderWithQueryClient(<SkillsTable tenant="acme" />, { client });

    await user.click(screen.getByRole("combobox", { name: /skill-000/ }));
    await user.click(await screen.findByRole("option", { name: /可选|Optional/ }));
    await waitFor(() => expect(screen.getByRole("combobox", { name: /skill-000/ })).toBeDisabled());
    expect(screen.getByRole("combobox", { name: /skill-001/ })).toBeEnabled();

    await user.click(screen.getByRole("combobox", { name: /skill-001/ }));
    await user.click(await screen.findByRole("option", { name: /可选|Optional/ }));
    await waitFor(() => expect(screen.getByRole("combobox", { name: /skill-001/ })).toBeDisabled());
    expect(screen.getByRole("combobox", { name: /skill-000/ })).toBeDisabled();

    reqB.resolve(undefined);
    await waitFor(() => expect(screen.getByRole("combobox", { name: /skill-001/ })).toBeEnabled());
    expect(screen.getByRole("combobox", { name: /skill-000/ })).toBeDisabled();

    reqA.reject(new Error("network timeout"));
    await waitFor(() => expect(screen.getByRole("combobox", { name: /skill-000/ })).toBeEnabled());
  });

  it("preserves per-row pending state when a virtualized row unmounts and remounts while in flight", async () => {
    const user = userEvent.setup();
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      const skills = makeSkills(200);
      const req0 = deferred<unknown>();
      const client = createTestQueryClient();
      client.setQueryData(capKeys.list("acme", "skill"), { items: skills });
      vi.spyOn(api.skills, "list").mockResolvedValue({ items: skills });
      vi.spyOn(api.capabilities, "setAssignment").mockReturnValue(req0.promise as never);

      const { container } = renderWithQueryClient(<SkillsTable tenant="acme" />, { client });
      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 520 });

      await user.click(screen.getByRole("combobox", { name: /skill-000/ }));
      await user.click(await screen.findByRole("option", { name: /可选|Optional/ }));
      await waitFor(() =>
        expect(screen.getByRole("combobox", { name: /skill-000/ })).toBeDisabled(),
      );

      act(() => {
        scroller.scrollTop = 120 * 52;
        fireEvent.scroll(scroller);
      });
      expect(screen.queryByRole("combobox", { name: /skill-000/ })).toBeNull();

      act(() => {
        scroller.scrollTop = 0;
        fireEvent.scroll(scroller);
      });
      expect(screen.getByRole("combobox", { name: /skill-000/ })).toBeDisabled();

      req0.resolve(undefined);
      await waitFor(() =>
        expect(screen.getByRole("combobox", { name: /skill-000/ })).toBeEnabled(),
      );
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("tracks concurrent status and delete mutations per row without clobbering pending state", async () => {
    const user = userEvent.setup();
    const skills = makeSkills(2);
    const statusDef = deferred<Skill>();
    const deleteDef = deferred<unknown>();
    const client = createTestQueryClient();
    client.setQueryData(capKeys.list("acme", "skill"), { items: skills });
    vi.spyOn(api.skills, "list").mockResolvedValue({ items: skills });
    vi.spyOn(api.skills, "update").mockReturnValue(statusDef.promise);
    vi.spyOn(api.skills, "delete").mockReturnValue(deleteDef.promise as never);

    renderWithQueryClient(<SkillsTable tenant="acme" />, { client });

    const row0 = screen.getByRole("row", { name: /skill-000/ });
    await user.click(within(row0).getByRole("button", { name: /skill-000/ }));
    await user.click(await screen.findByRole("menuitem", { name: /停用|Disable/ }));

    const row1 = screen.getByRole("row", { name: /skill-001/ });
    await user.click(within(row1).getByRole("button", { name: /skill-001/ }));
    await user.click(await screen.findByRole("menuitem", { name: /删除|Delete/ }));
    await user.click(await screen.findByRole("button", { name: /^删除$|^Delete$/ }));

    deleteDef.resolve(undefined);
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());

    await user.click(
      within(screen.getByRole("row", { name: /skill-000/ })).getByRole("button", {
        name: /skill-000/,
      }),
    );
    expect(await screen.findByRole("menuitem", { name: /停用|Disable/ })).toHaveAttribute(
      "aria-disabled",
      "true",
    );

    statusDef.resolve({ ...skills[0]!, status: "disabled" });
    await waitFor(() =>
      expect(screen.getByRole("menuitem", { name: /停用|Disable/ })).not.toHaveAttribute(
        "aria-disabled",
        "true",
      ),
    );
  });

  it("closes lifted confirmation immediately when target disappears, tenant changes, or permissions are revoked", async () => {
    const user = userEvent.setup();
    const skills = makeSkills(2);
    const otherSkills = makeSkills(2);
    const client = createTestQueryClient();
    client.setQueryData(capKeys.list("acme", "skill"), { items: skills });
    client.setQueryData(capKeys.list("other", "skill"), { items: otherSkills });
    vi.spyOn(api.skills, "list").mockImplementation((args) =>
      Promise.resolve({
        items: args?.headers?.["X-OpenGent-Tenant"] === "other" ? otherSkills : skills,
      }),
    );
    const deleteSpy = vi.spyOn(api.skills, "delete").mockResolvedValue(undefined as never);
    const updateSpy = vi.spyOn(api.skills, "update").mockResolvedValue(skills[0]!);

    const { rerender } = renderWithQueryClient(<SkillsTable tenant="acme" />, { client });

    await user.click(
      within(screen.getByRole("row", { name: /skill-000/ })).getByRole("button", {
        name: /skill-000/,
      }),
    );
    await user.click(await screen.findByRole("menuitem", { name: /删除|Delete/ }));
    expect(await screen.findByRole("alertdialog")).toBeVisible();

    act(() => {
      client.setQueryData(capKeys.list("acme", "skill"), { items: [skills[1]!] });
    });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(deleteSpy).not.toHaveBeenCalled();

    act(() => {
      client.setQueryData(capKeys.list("acme", "skill"), { items: skills });
    });
    const restoredRow0 = await screen.findByRole("row", { name: /skill-000/ });
    await user.click(within(restoredRow0).getByRole("button", { name: /skill-000/ }));
    await user.click(await screen.findByRole("menuitem", { name: /删除|Delete/ }));
    expect(await screen.findByRole("alertdialog")).toBeVisible();

    rerender(<SkillsTable tenant="other" />);
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(deleteSpy).not.toHaveBeenCalled();

    rerender(<SkillsTable tenant="acme" />);
    const acmeRow0 = await screen.findByRole("row", { name: /skill-000/ });
    await user.click(within(acmeRow0).getByRole("button", { name: /skill-000/ }));
    await user.click(await screen.findByRole("menuitem", { name: /拉黑|Block/ }));
    expect(await screen.findByRole("alertdialog")).toBeVisible();

    vi.mocked(access.useCan).mockReturnValue(false);
    rerender(<SkillsTable tenant="acme" />);
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(updateSpy).not.toHaveBeenCalled();

    vi.mocked(access.useCan).mockReturnValue(true);
    rerender(<SkillsTable tenant="acme" />);
    const acmeRow0Again = await screen.findByRole("row", { name: /skill-000/ });
    await user.click(within(acmeRow0Again).getByRole("button", { name: /skill-000/ }));
    await user.click(await screen.findByRole("menuitem", { name: /拉黑|Block/ }));
    expect(await screen.findByRole("alertdialog")).toBeVisible();

    act(() => {
      client.setQueryData(capKeys.list("acme", "skill"), {
        items: [{ ...skills[0]!, status: "blocked" }, skills[1]!],
      });
    });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(updateSpy).not.toHaveBeenCalled();
  });

  it.each([
    ["{ArrowDown}", "Edit"],
    ["{Enter}", "Edit"],
    [" ", "Edit"],
    ["{ArrowUp}", /删除|Delete/],
  ] as const)(
    "preserves first-open keyboard focus semantics for %s and restores trigger focus on Escape",
    async (key, expectedItemName) => {
      const user = userEvent.setup();
      const onEdit = vi.fn();

      renderWithQueryClient(
        <CapabilityMenu
          tenant="acme"
          kind="skill"
          item={{ id: "skl_kbd", name: "kbd-skill", status: "active" }}
          canBlock={false}
          actions={[
            { key: "disabled-first", label: "DisabledFirst", disabled: true, onSelect: vi.fn() },
            { key: "edit", label: "Edit", onSelect: onEdit },
          ]}
        />,
      );

      const trigger = screen.getByRole("button", { name: /kbd-skill/ });
      trigger.focus();
      await user.keyboard(key);

      const expectedItem = await screen.findByRole("menuitem", { name: expectedItemName });
      await waitFor(() => expect(document.activeElement).toBe(expectedItem));

      await user.keyboard("{Escape}");
      const mountedTrigger = screen.getByRole("button", { name: /kbd-skill/ });
      await waitFor(() => expect(document.activeElement).toBe(mountedTrigger));

      await user.keyboard("{ArrowDown}");
      const editItem = await screen.findByRole("menuitem", { name: "Edit" });
      await waitFor(() => expect(document.activeElement).toBe(editItem));
      await user.keyboard("{Enter}");
      expect(onEdit).toHaveBeenCalledTimes(1);
    },
  );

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

  it("virtualizes large MCP scan finding lists with measured variable heights and reaches finding 5000 without drift", async () => {
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    class MeasuredFindingRO {
      private readonly cb: ResizeObserverCallback;
      private readonly targets = new Set<Element>();
      constructor(cb: ResizeObserverCallback) {
        this.cb = cb;
      }
      observe(target: Element) {
        this.targets.add(target);
        const idxAttr = target.getAttribute("data-finding-index");
        if (idxAttr === null) return;
        const idx = Number(idxAttr);
        const blockSize = idx % 2 === 0 ? 164 : 72;
        this.cb(
          [
            {
              target,
              borderBoxSize: [{ inlineSize: 320, blockSize }],
              contentBoxSize: [{ inlineSize: 320, blockSize }],
              contentRect: { width: 320, height: blockSize } as DOMRectReadOnly,
              devicePixelContentBoxSize: [],
            } as unknown as ResizeObserverEntry,
          ],
          this as unknown as ResizeObserver,
        );
      }
      unobserve(target: Element) {
        this.targets.delete(target);
      }
      disconnect() {
        this.targets.clear();
      }
    }
    vi.stubGlobal("ResizeObserver", MeasuredFindingRO);

    try {
      const findings = Array.from({ length: 5000 }, (_, i) => ({
        rule_id: `RULE_${i}`,
        severity: i % 2 === 0 ? ("high" as const) : ("medium" as const),
        category: "execution" as const,
        path: `src/deep/nested/directory/component/file_${i}.ts`,
        line: i + 1,
        message:
          i % 2 === 0
            ? `Long wrapping security finding message #${i} `.repeat(6)
            : `Short finding ${i}`,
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
      expect(within(dialog).queryByText("RULE_4999")).toBeNull();
      expect(dialog.querySelectorAll("[data-finding-index]").length).toBeLessThan(30);

      const scroller = dialog.querySelector<HTMLElement>(
        '[data-slot="mcp-scan-findings-scroller"]',
      )!;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 288 });

      act(() => {
        scroller.scrollTop = 2500 * 84;
        fireEvent.scroll(scroller);
      });
      expect(within(dialog).getByText("RULE_2500")).toBeVisible();

      act(() => {
        scroller.scrollTop = 5000 * 170;
        fireEvent.scroll(scroller);
      });
      expect(within(dialog).getByText("RULE_4999")).toBeVisible();
      const innerList = scroller.firstElementChild as HTMLElement;
      expect(innerList.style.paddingBottom).toBe("0px");
    } finally {
      vi.stubGlobal("ResizeObserver", origRO);
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });
});
