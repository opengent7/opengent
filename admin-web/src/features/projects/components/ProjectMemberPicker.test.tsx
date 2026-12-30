import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ProjectMemberPicker } from "~/features/projects/components/ProjectMemberPicker";

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView ??= () => {};
});

afterEach(() => vi.restoreAllMocks());

describe("ProjectMemberPicker closed-popover deferral", () => {
  it("does not query project members on mount while closed, and fetches on popover open", async () => {
    const user = userEvent.setup();
    const listMembers = vi.spyOn(api.projects, "listMembers").mockResolvedValue({
      items: [
        { user_id: "usr_1", name: "Alice", email: "alice@example.com" },
        { user_id: "usr_2", name: "Bob", email: "bob@example.com" },
      ],
    } as never);
    const listTenantMembers = vi.spyOn(api.members, "listTenant").mockResolvedValue({
      items: [],
    } as never);
    const onChange = vi.fn();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={qc}>
        <ProjectMemberPicker
          tenant="acme"
          project="prj_1"
          label="成员"
          placeholder="选择成员"
          value=""
          onChange={onChange}
        />
      </QueryClientProvider>,
    );

    const trigger = screen.getByRole("combobox", { name: "成员" });
    expect(trigger).toBeVisible();
    expect(listMembers).not.toHaveBeenCalled();
    expect(listTenantMembers).not.toHaveBeenCalled();

    await user.click(trigger);
    await waitFor(() => expect(listMembers).toHaveBeenCalledTimes(1));
    await user.click(await screen.findByRole("option", { name: "Bob / bob@example.com" }));
    expect(onChange).toHaveBeenCalledWith("usr_2");
  });

  it("resolves a pre-selected member label without fetching project member search while closed", async () => {
    const listMembers = vi.spyOn(api.projects, "listMembers").mockResolvedValue({
      items: [],
    } as never);
    const listTenantMembers = vi.spyOn(api.members, "listTenant").mockResolvedValue({
      items: [{ user_id: "usr_1", name: "Alice", email: "alice@example.com" }],
    } as never);
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={qc}>
        <ProjectMemberPicker
          tenant="acme"
          project="prj_1"
          label="成员"
          placeholder="选择成员"
          value="usr_1"
          onChange={vi.fn()}
        />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(screen.getByRole("combobox")).toHaveTextContent("Alice"));
    expect(listMembers).not.toHaveBeenCalled();
    expect(listTenantMembers).toHaveBeenCalledTimes(1);
  });

  it("retries failed project member search cleanly when the popover is reopened", async () => {
    const user = userEvent.setup();
    const listMembers = vi
      .spyOn(api.projects, "listMembers")
      .mockRejectedValueOnce(new Error("member search down"))
      .mockResolvedValueOnce({
        items: [{ user_id: "usr_2", name: "Bob", email: "bob@example.com" }],
      } as never);
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    });

    render(
      <QueryClientProvider client={qc}>
        <ProjectMemberPicker
          tenant="acme"
          project="prj_1"
          label="成员"
          placeholder="选择成员"
          value=""
          onChange={vi.fn()}
        />
      </QueryClientProvider>,
    );

    const trigger = screen.getByRole("combobox", { name: "成员" });
    await user.click(trigger);
    await waitFor(() => expect(listMembers).toHaveBeenCalledTimes(1));
    await user.keyboard("{Escape}");

    await user.click(trigger);
    await waitFor(() => expect(listMembers).toHaveBeenCalledTimes(2));
    expect(await screen.findByRole("option", { name: "Bob / bob@example.com" })).toBeVisible();
  });
});
