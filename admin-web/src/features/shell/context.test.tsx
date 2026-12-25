import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { act, render, screen } from "@testing-library/react";
import { Profiler } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { meKeys } from "~/features/auth/api";
import type { TenantAccess } from "~/features/access/permissions";
import { useCan } from "~/features/access/useCan";
import { AppShell } from "./components/AppShell";
import { useShellStore } from "./store";
import * as context from "./context";
import * as pending from "./pending";

vi.mock("@tanstack/react-query", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@tanstack/react-query")>();
  return {
    ...actual,
    useQuery: (options: Parameters<typeof actual.useQuery>[0]) =>
      actual.useQuery({ ...options, enabled: false }),
  };
});

afterEach(() => vi.restoreAllMocks());

function setup(shell = false) {
  vi.spyOn(window, "scrollTo").mockImplementation(() => {});
  let role: TenantAccess["tenantRole"] = "tenant_admin";
  let managedProjectIds: string[] = [];
  let isSuperAdmin = false;
  let gateway = true;
  const renders = vi.fn();
  let duration = 0;
  function Permissions() {
    const access = context.useCurrentAccess();
    const tenant = context.useCurrentTenant();
    const admin = useCan("users.view");
    const project = useCan("project.manage", { projectId: "one" });
    const audit = useCan("audit.view");
    renders();
    return (
      <output>
        {[
          tenant?.slug,
          tenant?.security_policy.instance_model_gateway,
          access?.tenantRole,
          access?.viaPlatform,
          admin,
          project,
          audit,
        ].join("/")}
      </output>
    );
  }
  const root = createRootRoute();
  const app = createRoute({
    getParentRoute: () => root,
    id: "_app",
    component: () => (
      <Profiler
        id="shell"
        onRender={(_, __, ms) => {
          duration += ms;
        }}
      >
        <Permissions />
        {shell && <AppShell />}
      </Profiler>
    ),
  });
  const page = createRoute({
    getParentRoute: () => app,
    path: "t/$tenantSlug",
    beforeLoad: ({ params }) => {
      const tenant = {
        id: params.tenantSlug,
        slug: params.tenantSlug,
        name: params.tenantSlug,
        status: "active" as const,
      };
      return {
        access: {
          tenant,
          tenantRole: role,
          managedProjectIds: [...managedProjectIds],
          isSuperAdmin,
          viaPlatform: isSuperAdmin && role !== "tenant_admin",
        } satisfies TenantAccess,
        tenant: { ...tenant, branding: {}, security_policy: { instance_model_gateway: gateway } },
      };
    },
  });
  const platform = createRoute({ getParentRoute: () => app, path: "platform" });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([page, platform])]),
    history: createMemoryHistory({ initialEntries: ["/t/acme"] }),
  });
  const client = new QueryClient();
  client.setQueryData(meKeys.me(), {
    user: { id: "usr", name: "Alex", email: "alex@example.com" },
    tenants: [],
  });
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return {
    router,
    renders,
    measure: () => {
      duration = 0;
      return () => duration;
    },
    update: async (
      nextRole: TenantAccess["tenantRole"],
      projects: string[],
      platform = false,
      enabled = true,
    ) => {
      role = nextRole;
      managedProjectIds = projects;
      isSuperAdmin = platform;
      gateway = enabled;
      await act(async () => {
        await router.invalidate();
      });
    },
  };
}

it("propagates role, project, platform, tenant and nested policy changes on navigation or invalidation", async () => {
  const { router, update } = setup();
  const result = await screen.findByRole("status");
  expect(result.textContent).toBe("acme/true/tenant_admin/false/true/true/true");
  await update("auditor", []);
  expect(result.textContent).toBe("acme/true/auditor/false/false/false/true");
  await update("member", ["one"]);
  expect(result.textContent).toBe("acme/true/member/false/false/true/false");
  await update("member", ["two"]);
  expect(result.textContent).toBe("acme/true/member/false/false/false/false");
  await update(null, [], true);
  expect(result.textContent).toBe("acme/true//true/true/true/true");
  await update(null, [], true, false);
  expect(result.textContent).toBe("acme/false//true/true/true/true");
  await update("member", []);
  expect(result.textContent).toBe("acme/true/member/false/false/false/false");
  await act(async () => {
    await router.navigate({ to: "/t/$tenantSlug", params: { tenantSlug: "beta" } });
  });
  expect(result.textContent).toBe("beta/true/member/false/false/false/false");
  await update("tenant_admin", []);
  await act(async () => {
    await router.navigate({ href: "/platform" });
  });
  expect(result.textContent).toBe("////false/false/false");
});

it("skips shell and permission consumers on search-only navigations", async () => {
  const access = vi.spyOn(context, "useCurrentAccess");
  const tenant = vi.spyOn(context, "useCurrentTenant");
  const counts = vi.spyOn(pending, "useTenantPendingCounts");
  const { router, renders, measure } = setup(true);
  await screen.findByText("acme/true/tenant_admin/false/true/true/true");
  const hooks = [access, tenant, counts, renders];
  for (const hook of hooks) {
    expect(hook).toHaveBeenCalled();
    hook.mockClear();
  }
  const elapsed = measure();
  for (const query of ["q=a", "q=ab", "status=active", "cursor=2"]) {
    await act(async () => {
      await router.navigate({ href: "/t/acme?" + query });
    });
    expect(router.state.location.searchStr).toBe("?" + query);
    expect(useShellStore.getState().lastConsolePath).toBe("/t/acme?" + query);
  }
  console.log(
    "shell",
    hooks.map((h) => h.mock.calls.length),
    elapsed(),
  );
  for (const hook of hooks) expect(hook).not.toHaveBeenCalled();
});
