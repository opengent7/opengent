import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { ProjectsPage } from "~/features/projects/components/ProjectsPage";
import { Profile, trackSearchRenders } from "~/test/searchRenders";

const mocks = vi.hoisted(() => ({
  navigate: vi.fn(),
}));

vi.mock("@tanstack/react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-router")>()),
  useNavigate: () => mocks.navigate,
  Link: ({ children, className }: { children: React.ReactNode; className?: string }) => (
    <a href="#mock" className={className}>
      {children}
    </a>
  ),
}));

const ADMIN_ACCESS: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

vi.mock("~/features/shell/context", () => ({
  useCurrentAccess: () => ADMIN_ACCESS,
}));

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
});

beforeEach(() => {
  mocks.navigate.mockReset();
  vi.spyOn(api.projects, "list").mockResolvedValue({
    items: [
      {
        id: "prj_1",
        tenant_id: "tnt_acme",
        slug: "alpha",
        name: "Alpha",
        status: "active",
        my_role: "project_admin",
        member_count: 3,
        instance_count: 1,
        created_at: "2026-10-10T08:00:00Z",
        updated_at: "2026-10-10T08:00:00Z",
      },
    ],
  } as never);
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

function renderProjects(q = "") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <Profile>
        <ProjectsPage q={q} status="all" />
      </Profile>
    </QueryClientProvider>,
  );
}

describe("ProjectsPage debounced search", () => {
  it("echoes input immediately without navigating per keystroke and commits once after debounce", () => {
    vi.useFakeTimers();
    renderProjects("");

    const input = screen.getByRole("textbox");
    fireEvent.change(input, { target: { value: "a" } });
    fireEvent.change(input, { target: { value: "al" } });
    fireEvent.change(input, { target: { value: "alp" } });

    expect(input).toHaveValue("alp");
    expect(mocks.navigate).not.toHaveBeenCalled();

    act(() => {
      vi.advanceTimersByTime(300);
    });

    expect(mocks.navigate).toHaveBeenCalledTimes(1);
    const call = mocks.navigate.mock.calls[0]![0] as {
      search: (prev: { q: string; status: string }) => { q: string; status: string };
      replace: boolean;
    };
    expect(call.replace).toBe(true);
    expect(call.search({ q: "", status: "all" })).toEqual({ q: "alp", status: "all" });
  });

  it("clears the URL filter immediately when the clear button is clicked", () => {
    renderProjects("alp");

    const input = screen.getByRole("textbox");
    expect(input).toHaveValue("alp");

    fireEvent.click(screen.getByRole("button", { name: /清空|Clear/ }));
    expect(input).toHaveValue("");
    expect(mocks.navigate).toHaveBeenCalledTimes(1);
    const call = mocks.navigate.mock.calls[0]![0] as {
      search: (prev: { q: string; status: string }) => { q: string; status: string };
    };
    expect(call.search({ q: "alp", status: "all" })).toEqual({ q: "", status: "all" });
  });
});

it("isolates six keystrokes from table rows", async () => {
  const checkSearchRenders = trackSearchRenders();
  renderProjects();
  await screen.findByText("Alpha");
  checkSearchRenders();
});

it.each(["", "alpha"])("resets the draft and URL together from %j without a late commit", (q) => {
  vi.useFakeTimers();
  renderProjects(q);
  const input = screen.getByRole("textbox");
  fireEvent.change(input, { target: { value: "pending" } });
  fireEvent.click(screen.getAllByRole("button", { name: "重置筛选" })[0]!);
  expect(input).toHaveValue("");
  act(() => vi.advanceTimersByTime(500));
  expect(mocks.navigate).toHaveBeenCalledTimes(1);
  expect(mocks.navigate.mock.calls[0]![0].search({ q, status: "archived" })).toEqual({
    q: "",
    status: "all",
  });
});
