import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { meKeys } from "~/features/auth/api";
import { UsersPage } from "~/features/users/components/UsersPage";
import { Profile, trackSearchRenders } from "~/test/searchRenders";

type Member = components["schemas"]["TenantMember"];
type Invitation = components["schemas"]["Invitation"];
type Me = Awaited<ReturnType<typeof api.me.get>>;
type Project = Awaited<ReturnType<typeof api.projects.list>>["items"][number];

const mocks = vi.hoisted(() => ({ navigate: vi.fn(), invalidate: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => mocks.navigate,
  useRouter: () => ({ invalidate: mocks.invalidate }),
}));

afterEach(() => {
  vi.restoreAllMocks();
  mocks.navigate.mockReset();
  mocks.invalidate.mockReset();
});

const ALICE: Member = {
  user_id: "usr_alice",
  email: "alice@example.com",
  name: "Alice",
  role: "tenant_admin",
  status: "active",
  joined_at: "2026-09-01T08:00:00Z",
  last_login_at: "2026-10-01T08:00:00Z",
};
const BOB: Member = {
  user_id: "usr_bob",
  email: "bob@example.com",
  name: "",
  role: "member",
  status: "active",
  joined_at: "2026-09-02T08:00:00Z",
};
const CAROL: Member = {
  ...BOB,
  user_id: "usr_carol",
  email: "carol@example.com",
  status: "disabled",
};

const INVITATION: Invitation = {
  id: "inv_1",
  email: "dave@example.com",
  role: "member",
  project_ids: ["prj_web", "prj_gone"],
  expires_at: "2999-01-01T00:00:00Z",
  created_at: "2026-10-01T08:00:00Z",
};

type SetupOptions = {
  tab?: "members" | "invitations";
  cursor?: string;
  members?: Member[];
  nextPageToken?: string;
  invitations?: Invitation[];
  projects?: Project[];
  membersError?: ApiError;
};

function setup(opts: SetupOptions = {}) {
  let members = opts.members ?? [ALICE, BOB, CAROL];
  const listMembers = vi
    .spyOn(api.members, "listTenant")
    .mockImplementation(async () => ({ items: members, next_page_token: opts.nextPageToken }));
  if (opts.membersError) listMembers.mockRejectedValueOnce(opts.membersError);
  const updateMember = vi.spyOn(api.members, "updateTenant").mockImplementation(async (req) => {
    const next = {
      ...members.find((m) => m.user_id === req.path.user)!,
      ...(req.body.role ? { role: req.body.role } : {}),
      ...(req.body.status ? { status: req.body.status } : {}),
    };
    members = members.map((m) => (m.user_id === next.user_id ? next : m));
    return next;
  });
  const listInvitations = vi
    .spyOn(api.members, "listInvitations")
    .mockResolvedValue({ items: opts.invitations ?? [INVITATION] });
  const revokeInvitation = vi.spyOn(api.members, "revokeInvitation").mockResolvedValue(undefined);
  const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
    items: opts.projects ?? ([{ id: "prj_web", name: "Web", status: "active" }] as Project[]),
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  client.setQueryData(meKeys.me(), { user: { id: "usr_alice" } } as Me);
  render(
    <QueryClientProvider client={client}>
      <Profile>
        <UsersPage tenant="acme" tab={opts.tab ?? "members"} cursor={opts.cursor} />
      </Profile>
    </QueryClientProvider>,
  );
  return { listMembers, updateMember, listInvitations, revokeInvitation, listProjects };
}

const rowOf = async (email: string) => (await screen.findAllByText(email))[0]!.closest("tr")!;

function lastSearch(prev: Record<string, unknown>) {
  const { search, replace } = mocks.navigate.mock.calls.at(-1)![0] as {
    search: (prev: Record<string, unknown>) => Record<string, unknown>;
    replace: boolean;
  };
  expect(replace).toBe(true);
  return search(prev);
}

it("lists members and marks the current user", async () => {
  const { listMembers } = setup();

  const alice = within(await rowOf("alice@example.com"));
  expect(alice.getByText("Alice")).toBeVisible();
  expect(alice.getByText("（你）")).toBeVisible();
  expect(alice.getByText("租户管理员")).toBeVisible();
  expect(alice.getByText("正常")).toBeVisible();
  expect(alice.queryByText("从未登录")).not.toBeInTheDocument();

  const bob = within(await rowOf("bob@example.com"));
  expect(bob.getAllByText("bob@example.com")).toHaveLength(1);
  expect(bob.queryByText("（你）")).not.toBeInTheDocument();
  expect(bob.getByText("从未登录")).toBeVisible();
  expect(within(await rowOf("carol@example.com")).getByText("已停用")).toBeVisible();
  expect(listMembers).toHaveBeenCalledExactlyOnceWith({
    path: { tenant: "acme" },
    query: { page_size: 50, page_token: undefined },
    signal: expect.any(AbortSignal),
  });
});

it("changes a member's tenant role from the row menu", async () => {
  const user = userEvent.setup();
  const { updateMember } = setup();

  await rowOf("bob@example.com");
  await user.click(screen.getByRole("button", { name: "bob@example.com 的操作" }));
  expect(await screen.findByRole("menuitemradio", { name: "成员" })).toBeChecked();
  await user.click(screen.getByRole("menuitemradio", { name: "成员" }));
  expect(updateMember).not.toHaveBeenCalled();

  await user.click(screen.getByRole("button", { name: "bob@example.com 的操作" }));
  await user.click(await screen.findByRole("menuitemradio", { name: "审计员" }));
  await waitFor(() =>
    expect(updateMember).toHaveBeenCalledExactlyOnceWith({
      path: { tenant: "acme", user: "usr_bob" },
      body: { role: "auditor", status: undefined },
    }),
  );
  expect(await within(await rowOf("bob@example.com")).findByText("审计员")).toBeVisible();
});

it("asks for confirmation before disabling a member and restores one directly", async () => {
  const user = userEvent.setup();
  const { updateMember } = setup();

  await rowOf("bob@example.com");
  await user.click(screen.getByRole("button", { name: "bob@example.com 的操作" }));
  await user.click(await screen.findByRole("menuitem", { name: "停用" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("停用后 bob@example.com 无法再进入本租户");
  expect(updateMember).not.toHaveBeenCalled();
  await user.click(within(dialog).getByRole("button", { name: "停用" }));
  await waitFor(() =>
    expect(updateMember).toHaveBeenCalledExactlyOnceWith({
      path: { tenant: "acme", user: "usr_bob" },
      body: { role: undefined, status: "disabled" },
    }),
  );
  await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());

  await user.click(screen.getByRole("button", { name: "carol@example.com 的操作" }));
  expect(screen.queryByRole("menuitem", { name: "停用" })).not.toBeInTheDocument();
  await user.click(await screen.findByRole("menuitem", { name: "恢复" }));
  await waitFor(() =>
    expect(updateMember).toHaveBeenLastCalledWith({
      path: { tenant: "acme", user: "usr_carol" },
      body: { role: undefined, status: "active" },
    }),
  );
  expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
});

it("keeps the page cursor in the URL and drops it when switching tabs", async () => {
  const user = userEvent.setup();
  const { listMembers } = setup({ cursor: "cur_2", nextPageToken: "cur_3" });

  await rowOf("alice@example.com");
  expect(listMembers).toHaveBeenCalledWith({
    path: { tenant: "acme" },
    query: { page_size: 50, page_token: "cur_2" },
    signal: expect.any(AbortSignal),
  });
  await user.click(screen.getByRole("button", { name: "下一页" }));
  expect(lastSearch({ tab: "members", cursor: "cur_2" })).toEqual({
    tab: "members",
    cursor: "cur_3",
  });

  await user.click(screen.getByRole("tab", { name: "待接受的邀请" }));
  expect(lastSearch({ tab: "members", cursor: "cur_2" })).toEqual({
    tab: "invitations",
    cursor: undefined,
  });
});

it("lists pending invitations and revokes one after confirmation", async () => {
  const user = userEvent.setup();
  const { revokeInvitation } = setup({
    tab: "invitations",
    invitations: [
      INVITATION,
      {
        ...INVITATION,
        id: "inv_2",
        email: "erin@example.com",
        project_ids: [],
        expires_at: "2020-01-01T00:00:00Z",
      },
    ],
  });

  const dave = within(await rowOf("dave@example.com"));
  expect(await dave.findByText("Web")).toBeVisible();
  expect(dave.getByText("prj_gone")).toBeVisible();
  expect(dave.queryByText("已过期")).not.toBeInTheDocument();
  const erin = within(await rowOf("erin@example.com"));
  expect(erin.getByText("已过期")).toBeVisible();
  expect(erin.getByText("—")).toBeVisible();

  await user.click(dave.getByRole("button", { name: "撤销" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("dave@example.com 将无法再使用这份邀请。");
  expect(revokeInvitation).not.toHaveBeenCalled();
  await user.click(within(dialog).getByRole("button", { name: "撤销" }));
  await waitFor(() =>
    expect(revokeInvitation).toHaveBeenCalledExactlyOnceWith({
      path: { tenant: "acme", invitation: "inv_1" },
    }),
  );
});

it("reports a load failure by error code and retries", async () => {
  const user = userEvent.setup();
  const { listMembers } = setup({
    membersError: new ApiError(
      403,
      "PERMISSION_DENIED",
      "Untranslated server error",
      {},
      "req_members",
    ),
  });

  expect(await screen.findByText("加载失败")).toBeVisible();
  expect(screen.getByText("没有权限执行该操作。")).toBeVisible();
  expect(screen.getByText(/req_members/)).toBeVisible();
  expect(screen.queryByText("Untranslated server error")).not.toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "重试" }));
  expect(await screen.findByText("alice@example.com")).toBeVisible();
  expect(listMembers).toHaveBeenCalledTimes(2);
});

it("isolates six keystrokes from table rows", async () => {
  const checkSearchRenders = trackSearchRenders();
  setup();
  await rowOf("alice@example.com");
  checkSearchRenders();
});

it.each([
  { count: 0, expectedOverflow: null },
  { count: 1, expectedOverflow: null },
  { count: 3, expectedOverflow: null },
  { count: 4, expectedOverflow: "+1" },
  { count: 1000, expectedOverflow: "+997" },
])(
  "caps invitation project badges at 3 with overflow badge for $count projects",
  async ({ count, expectedOverflow }) => {
    const projectIds = Array.from({ length: count }, (_, i) => `prj_${i}`);
    const projects = projectIds.map(
      (id, i) => ({ id, name: `Proj ${i}`, status: "active" }) as Project,
    );
    setup({
      tab: "invitations",
      projects,
      invitations: [
        {
          ...INVITATION,
          id: `inv_${count}`,
          email: `bulk-${count}@example.com`,
          project_ids: projectIds,
        },
      ],
    });

    const row = await rowOf(`bulk-${count}@example.com`);
    const cells = within(row).getAllByRole("cell");
    const projectsCell = cells[2]!;

    if (count === 0) {
      expect(within(projectsCell).getByText("—")).toBeVisible();
      expect(projectsCell.querySelectorAll('[data-slot="badge"]')).toHaveLength(0);
      return;
    }

    await within(projectsCell).findByText("Proj 0");
    const badges = projectsCell.querySelectorAll('[data-slot="badge"]');
    if (expectedOverflow === null) {
      expect(badges).toHaveLength(count);
      expect(within(projectsCell).queryByText(/^\+/)).toBeNull();
    } else {
      expect(badges).toHaveLength(4);
      const overflow = within(projectsCell).getByText(expectedOverflow);
      expect(overflow).toBeVisible();
      expect(overflow.getAttribute("title")).toContain("Proj 3");
      if (count === 1000) {
        expect(overflow.getAttribute("title")).toContain("+977");
      }
    }
  },
);

it("skips tenantProjectsQuery on invitations tab when no invitation references projects and isolates search keystrokes", async () => {
  const checkSearchRenders = trackSearchRenders();
  const { listProjects } = setup({
    tab: "invitations",
    invitations: [{ ...INVITATION, id: "inv_none", email: "plain@example.com", project_ids: [] }],
  });

  await rowOf("plain@example.com");
  expect(listProjects).not.toHaveBeenCalled();
  checkSearchRenders();
});
