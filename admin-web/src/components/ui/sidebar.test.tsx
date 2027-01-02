import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import {
  setMobileSidebarSheetLoaderForTest,
  Sidebar,
  SidebarContent,
  SidebarGroup,
  SidebarGroupLabel,
  SidebarInset,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  SidebarRail,
  SidebarTrigger,
} from "~/components/ui/sidebar";
import { i18n } from "~/i18n";

function mockDesktopViewport(isMobile: boolean) {
  Object.defineProperty(window, "innerWidth", {
    configurable: true,
    value: isMobile ? 390 : 1280,
  });
  vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
    matches: isMobile,
    media: query,
    onchange: null,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
    dispatchEvent: () => false,
  }));
}

afterEach(() => {
  setMobileSidebarSheetLoaderForTest(null);
  vi.restoreAllMocks();
});

describe("Sidebar layout stability and interactions", () => {
  it("omits width, position, margin, and all-property layout transitions on sidebar layout elements", () => {
    mockDesktopViewport(false);
    const { container } = render(
      <SidebarProvider defaultOpen={true}>
        <Sidebar collapsible="icon">
          <SidebarContent>
            <SidebarGroup>
              <SidebarGroupLabel>Workspace</SidebarGroupLabel>
            </SidebarGroup>
          </SidebarContent>
          <SidebarRail />
        </Sidebar>
        <SidebarInset>
          <SidebarTrigger />
        </SidebarInset>
      </SidebarProvider>,
    );

    const gap = container.querySelector('[data-slot="sidebar-gap"]')!;
    const sidebarContainer = container.querySelector('[data-slot="sidebar-container"]')!;
    const rail = container.querySelector('[data-slot="sidebar-rail"]')!;
    const groupLabel = container.querySelector('[data-slot="sidebar-group-label"]')!;

    expect(gap.className).not.toMatch(/transition-|duration-200/);
    expect(sidebarContainer.className).not.toMatch(/transition-|duration-200/);
    expect(rail.className).not.toMatch(/transition-all|transition-\[/);
    expect(groupLabel.className).not.toMatch(/transition-\[margin|duration-200/);
  });

  it("toggles via trigger click and Cmd/Ctrl+B keyboard shortcut and writes sidebar_state cookie", async () => {
    mockDesktopViewport(false);
    const user = userEvent.setup();
    const { container } = render(
      <SidebarProvider defaultOpen={true}>
        <Sidebar collapsible="icon">
          <SidebarContent />
          <SidebarRail />
        </Sidebar>
        <SidebarInset>
          <SidebarTrigger />
        </SidebarInset>
      </SidebarProvider>,
    );

    const sidebar = container.querySelector('[data-slot="sidebar"]')!;
    expect(sidebar).toHaveAttribute("data-state", "expanded");

    const trigger = container.querySelector<HTMLButtonElement>('[data-sidebar="trigger"]')!;
    await user.click(trigger);
    expect(sidebar).toHaveAttribute("data-state", "collapsed");
    expect(document.cookie).toContain("sidebar_state=false");

    fireEvent.keyDown(window, { key: "b", metaKey: true });
    expect(sidebar).toHaveAttribute("data-state", "expanded");
    expect(document.cookie).toContain("sidebar_state=true");

    fireEvent.keyDown(window, { key: "b", ctrlKey: true });
    expect(sidebar).toHaveAttribute("data-state", "collapsed");
    expect(document.cookie).toContain("sidebar_state=false");
  });

  it("opens the mobile sheet drawer when toggled on mobile viewports", async () => {
    mockDesktopViewport(true);
    const user = userEvent.setup();
    const { container } = render(
      <SidebarProvider defaultOpen={true}>
        <Sidebar collapsible="icon">
          <SidebarContent>
            <div>Mobile Nav Content</div>
          </SidebarContent>
        </Sidebar>
        <SidebarInset>
          <SidebarTrigger />
        </SidebarInset>
      </SidebarProvider>,
    );

    expect(screen.queryByText("Mobile Nav Content")).toBeNull();
    const trigger = container.querySelector<HTMLButtonElement>('[data-sidebar="trigger"]')!;
    await user.click(trigger);
    expect(await screen.findByText("Mobile Nav Content")).toBeVisible();
    expect(screen.getByText(i18n.t("shell:sidebar.mobileTitle"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("shell:sidebar.mobileDescription"))).toBeInTheDocument();
  });

  it("keeps the parent app mounted on mobile sheet chunk failure and recovers on retry or reset", async () => {
    mockDesktopViewport(true);
    let shouldFail = true;
    setMobileSidebarSheetLoaderForTest(async () => {
      if (shouldFail) {
        throw new Error("mobile sheet chunk offline");
      }
      return import("~/components/ui/sheet");
    });

    const user = userEvent.setup();
    const { container } = render(
      <SidebarProvider defaultOpen={true}>
        <Sidebar collapsible="icon">
          <SidebarContent>
            <div>Recovered Mobile Nav</div>
          </SidebarContent>
        </Sidebar>
        <SidebarInset>
          <SidebarTrigger />
          <div data-testid="app-shell-body">Main Shell Body</div>
        </SidebarInset>
      </SidebarProvider>,
    );

    const trigger = container.querySelector<HTMLButtonElement>('[data-sidebar="trigger"]')!;
    await user.click(trigger);

    const errorDialog = await screen.findByRole("dialog", {
      name: i18n.t("shell:sidebar.mobileTitle"),
    });
    expect(errorDialog).toBeVisible();
    expect(screen.getByTestId("app-shell-body")).toBeVisible();

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(trigger).toHaveFocus();
    expect(screen.getByTestId("app-shell-body")).toBeVisible();

    await user.click(trigger);
    expect(
      await screen.findByRole("dialog", { name: i18n.t("shell:sidebar.mobileTitle") }),
    ).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.close") }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(trigger).toHaveFocus();

    await user.click(trigger);
    expect(
      await screen.findByRole("dialog", { name: i18n.t("shell:sidebar.mobileTitle") }),
    ).toBeVisible();

    const backdrop = container.querySelector<HTMLElement>('[data-slot="sidebar-mobile-backdrop"]')!;
    await user.click(backdrop);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(trigger).toHaveFocus();

    await user.click(trigger);
    expect(
      await screen.findByRole("dialog", { name: i18n.t("shell:sidebar.mobileTitle") }),
    ).toBeVisible();

    shouldFail = false;
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.retry") }));
    expect(await screen.findByText("Recovered Mobile Nav")).toBeVisible();
    expect(screen.getByTestId("app-shell-body")).toBeVisible();
  });

  it("does not re-register the window keydown listener across repeated sidebar toggles", async () => {
    mockDesktopViewport(false);
    const user = userEvent.setup();
    const addSpy = vi.spyOn(window, "addEventListener");
    const removeSpy = vi.spyOn(window, "removeEventListener");

    const { container, unmount } = render(
      <SidebarProvider defaultOpen={true}>
        <Sidebar collapsible="icon">
          <SidebarContent />
        </Sidebar>
        <SidebarInset>
          <SidebarTrigger />
        </SidebarInset>
      </SidebarProvider>,
    );

    const initialKeydownAdds = addSpy.mock.calls.filter(([type]) => type === "keydown").length;
    const initialKeydownRemoves = removeSpy.mock.calls.filter(
      ([type]) => type === "keydown",
    ).length;
    expect(initialKeydownAdds).toBe(1);
    expect(initialKeydownRemoves).toBe(0);

    const trigger = container.querySelector<HTMLButtonElement>('[data-sidebar="trigger"]')!;
    for (let i = 0; i < 6; i += 1) {
      await user.click(trigger);
    }

    expect(addSpy.mock.calls.filter(([type]) => type === "keydown").length).toBe(1);
    expect(removeSpy.mock.calls.filter(([type]) => type === "keydown").length).toBe(0);

    unmount();
    expect(removeSpy.mock.calls.filter(([type]) => type === "keydown").length).toBe(1);
  });

  it("skips mounting SidebarMenuButton tooltips when expanded or mobile, and shows them when collapsed on desktop", async () => {
    mockDesktopViewport(false);
    const user = userEvent.setup();

    const { container } = render(
      <SidebarProvider defaultOpen={true}>
        <Sidebar collapsible="icon">
          <SidebarContent>
            <SidebarMenu>
              <SidebarMenuItem>
                <SidebarMenuButton tooltip="Dashboard">
                  <span>Dashboard</span>
                </SidebarMenuButton>
              </SidebarMenuItem>
              <SidebarMenuItem>
                <SidebarMenuButton tooltip="Settings">
                  <span>Settings</span>
                </SidebarMenuButton>
              </SidebarMenuItem>
            </SidebarMenu>
          </SidebarContent>
        </Sidebar>
        <SidebarInset>
          <SidebarTrigger />
        </SidebarInset>
      </SidebarProvider>,
    );

    const buttons = screen.getAllByRole("button", { name: /Dashboard|Settings/ });
    expect(buttons).toHaveLength(2);
    for (const btn of buttons) {
      expect(btn).not.toHaveAttribute("data-popup-open");
      fireEvent.focus(btn);
    }
    expect(screen.queryByRole("tooltip")).toBeNull();

    const trigger = container.querySelector<HTMLButtonElement>('[data-sidebar="trigger"]')!;
    await user.click(trigger);

    const collapsedDashboard = screen.getByRole("button", { name: "Dashboard" });
    fireEvent.focus(collapsedDashboard);
    expect(
      await screen.findByText("Dashboard", { selector: '[data-slot="tooltip-content"]' }),
    ).toBeVisible();
  });

  it("preserves focus on a focused SidebarMenuButton across Cmd+B collapse/expand without stealing external focus", () => {
    mockDesktopViewport(false);
    const { container } = render(
      <SidebarProvider defaultOpen={true}>
        <Sidebar collapsible="icon">
          <SidebarContent>
            <SidebarMenu>
              <SidebarMenuItem>
                <SidebarMenuButton tooltip="Dashboard">
                  <span>Dashboard</span>
                </SidebarMenuButton>
              </SidebarMenuItem>
              <SidebarMenuItem>
                <SidebarMenuButton tooltip="Settings">
                  <span>Settings</span>
                </SidebarMenuButton>
              </SidebarMenuItem>
            </SidebarMenu>
          </SidebarContent>
        </Sidebar>
        <SidebarInset>
          <button type="button">Outside Action</button>
        </SidebarInset>
      </SidebarProvider>,
    );

    const sidebar = container.querySelector('[data-slot="sidebar"]')!;
    const initialBtn = screen.getByRole("button", { name: "Dashboard" });
    initialBtn.focus();
    expect(initialBtn).toHaveFocus();

    fireEvent.keyDown(window, { key: "b", metaKey: true });
    expect(sidebar).toHaveAttribute("data-state", "collapsed");
    expect(screen.getByRole("button", { name: "Dashboard" })).toHaveFocus();

    fireEvent.keyDown(window, { key: "b", metaKey: true });
    expect(sidebar).toHaveAttribute("data-state", "expanded");
    expect(screen.getByRole("button", { name: "Dashboard" })).toHaveFocus();

    const outsideBtn = screen.getByRole("button", { name: "Outside Action" });
    outsideBtn.focus();
    expect(outsideBtn).toHaveFocus();

    fireEvent.keyDown(window, { key: "b", metaKey: true });
    expect(sidebar).toHaveAttribute("data-state", "collapsed");
    expect(outsideBtn).toHaveFocus();

    fireEvent.keyDown(window, { key: "b", metaKey: true });
    expect(sidebar).toHaveAttribute("data-state", "expanded");
    expect(outsideBtn).toHaveFocus();

    const settingsBtn = screen.getByRole("button", { name: "Settings" });
    settingsBtn.focus();
    settingsBtn.blur();
    fireEvent.keyDown(window, { key: "b", metaKey: true });
    expect(screen.getByRole("button", { name: "Settings" })).not.toHaveFocus();
  });
});
