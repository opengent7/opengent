import type { components } from "@opengent/sdk";
import { describe, expect, it, vi } from "vite-plus/test";

import {
  type Action,
  can,
  hasAdminAccess,
  landing,
  membershipHasAdminAccess,
  needsProjectsForTenantAccess,
  tenantAccess,
  type TenantAccess,
  tenantHome,
} from "~/features/access/permissions";

type Me = components["schemas"]["Me"];

const tenant = { id: "tnt_a", slug: "acme", name: "Acme", status: "active" as const };

function me(over: { superAdmin?: boolean; role?: "tenant_admin" | "member" | "auditor" } = {}): Me {
  return {
    user: {
      id: "usr_1",
      email: "a@example.com",
      name: "A",
      is_super_admin: over.superAdmin ?? false,
      must_change_password: false,
    },
    tenants: over.role ? [{ ...tenant, role: over.role }] : [],
  };
}

const projects = [
  { id: "prj_1", my_role: "project_admin" as const },
  { id: "prj_2", my_role: "project_member" as const },
  { id: "prj_3" },
];

const ALL: Action[] = [
  "dashboard.view",
  "projects.view",
  "project.create",
  "users.view",
  "service_accounts.view",
  "machines.view",
  "instances.view",
  "agents.view",
  "capabilities.view",
  "eval.manage",
  "config.view",
  "model_gateway.manage",
  "model_gateway_policy.read",
  "custom_images.view",
  "custom_image.manage",
  "custom_image.approve",
  "usage.view",
  "resource_usage.view",
  "audit.view",
  "settings.view",
];

const cases: { name: string; access: TenantAccess | null; visible: Action[]; manages: string[] }[] =
  [
    {
      name: "super admin (tenant view)",
      access: tenantAccess(me({ superAdmin: true }), tenant, []),
      visible: ALL,
      manages: ["prj_1", "prj_2", "prj_3"],
    },
    {
      name: "tenant admin",
      access: tenantAccess(me({ role: "tenant_admin" }), tenant, projects),
      visible: ALL,
      manages: ["prj_1", "prj_2", "prj_3"],
    },
    {
      name: "project admin",
      access: tenantAccess(me({ role: "member" }), tenant, projects),
      visible: ["projects.view", "custom_images.view", "usage.view", "resource_usage.view"],
      manages: ["prj_1"],
    },
    {
      name: "auditor",
      access: tenantAccess(me({ role: "auditor" }), tenant, []),
      visible: ["model_gateway_policy.read", "usage.view", "audit.view"],
      manages: [],
    },
    {
      name: "project member",
      access: tenantAccess(me({ role: "member" }), tenant, [
        { id: "prj_2", my_role: "project_member" },
      ]),
      visible: [],
      manages: [],
    },
  ];

describe("can", () => {
  it.each(cases)("$name", ({ access, visible, manages }) => {
    expect(access).not.toBeNull();
    const a = access!;
    expect(ALL.filter((action) => can(a, action))).toEqual(visible);
    expect(
      ["prj_1", "prj_2", "prj_3"].filter((id) => can(a, "project.manage", { projectId: id })),
    ).toEqual(manages);
    expect(hasAdminAccess(a)).toBe(visible.length > 0);
  });

  it("does not let a project admin manage a project without an id", () => {
    const a = tenantAccess(me({ role: "member" }), tenant, projects)!;
    expect(can(a, "project.manage")).toBe(false);
  });

  it("limits project admin usage to managed projects", () => {
    const a = tenantAccess(me({ role: "member" }), tenant, projects)!;
    expect(can(a, "usage.view")).toBe(true);
    expect(can(a, "usage.view", { projectId: "prj_1" })).toBe(true);
    expect(can(a, "usage.view", { projectId: "prj_2" })).toBe(false);
    expect(can(a, "usage.view", { projectId: "prj_other_tenant" })).toBe(false);
    expect(can(a, "resource_usage.view", { projectId: "prj_2" })).toBe(false);
  });

  it("lets an auditor read model usage but not resource usage", () => {
    const a = tenantAccess(me({ role: "auditor" }), tenant, [])!;
    expect(can(a, "usage.view")).toBe(true);
    expect(can(a, "resource_usage.view")).toBe(false);
  });

  it.each([0, 1, 4, 5, 200])(
    "checks project-scoped permissions accurately at frozen and unfrozen managedProjectIds length %i",
    (count) => {
      const mutable = Array.from({ length: count }, (_, i) => `prj_${i}`);
      const frozen = Object.freeze([...mutable]);
      for (const ids of [mutable, frozen]) {
        const a: TenantAccess = {
          tenant,
          isSuperAdmin: false,
          tenantRole: "member",
          viaPlatform: false,
          managedProjectIds: ids,
        };
        const actions: Action[] = [
          "project.manage",
          "resource_usage.view",
          "usage.view",
          "custom_image.manage",
        ];
        for (const action of actions) {
          if (count > 0) {
            expect(can(a, action, { projectId: "prj_0" })).toBe(true);
            expect(can(a, action, { projectId: `prj_${count - 1}` })).toBe(true);
          } else {
            expect(can(a, action, { projectId: "prj_0" })).toBe(false);
          }
          expect(can(a, action, { projectId: "prj_missing" })).toBe(false);
        }
        expect(can(a, "projects.view")).toBe(count > 0);
        expect(can(a, "custom_images.view")).toBe(count > 0);
      }
    },
  );

  it.each<{
    name: string;
    initial: string[];
    mutate: (ids: string[]) => void;
    expectedPresent: string[];
    expectedAbsent: string[];
  }>([
    {
      name: "equal-length in-place replacement",
      initial: ["a", "b", "c", "d", "e"],
      mutate: (ids) => {
        ids[4] = "f";
      },
      expectedPresent: ["a", "f"],
      expectedAbsent: ["e"],
    },
    {
      name: "equal-length splice replacement",
      initial: ["a", "b", "c", "d", "e"],
      mutate: (ids) => {
        ids.splice(2, 1, "z");
      },
      expectedPresent: ["a", "z", "e"],
      expectedAbsent: ["c"],
    },
    {
      name: "shrink then grow back to the same length",
      initial: ["a", "b", "c", "d", "e"],
      mutate: (ids) => {
        ids.pop();
        ids.push("x");
      },
      expectedPresent: ["a", "d", "x"],
      expectedAbsent: ["e"],
    },
    {
      name: "push across threshold 4 -> 5 then pop back 5 -> 4",
      initial: ["a", "b", "c", "d"],
      mutate: (ids) => {
        ids.push("e");
        ids.pop();
        ids[3] = "w";
      },
      expectedPresent: ["a", "w"],
      expectedAbsent: ["d", "e"],
    },
  ])(
    "matches includes() under mutable array mutation: $name",
    ({ initial, mutate, expectedPresent, expectedAbsent }) => {
      const ids = [...initial];
      const a: TenantAccess = {
        tenant,
        isSuperAdmin: false,
        tenantRole: "member",
        viaPlatform: false,
        managedProjectIds: ids,
      };
      expect(can(a, "project.manage", { projectId: ids[ids.length - 1] })).toBe(true);

      mutate(ids);

      for (const id of expectedPresent) {
        expect(can(a, "project.manage", { projectId: id })).toBe(true);
        expect(can(a, "resource_usage.view", { projectId: id })).toBe(true);
        expect(can(a, "custom_image.manage", { projectId: id })).toBe(true);
      }
      for (const id of expectedAbsent) {
        expect(can(a, "project.manage", { projectId: id })).toBe(false);
        expect(can(a, "resource_usage.view", { projectId: id })).toBe(false);
        expect(can(a, "custom_image.manage", { projectId: id })).toBe(false);
      }
    },
  );

  it("caches frozen managedProjectIds > 4 via WeakMap Set for repeated lookups", () => {
    const ids = Object.freeze(Array.from({ length: 500 }, (_, i) => `prj_${i}`));
    const a: TenantAccess = {
      tenant,
      isSuperAdmin: false,
      tenantRole: "member",
      viaPlatform: false,
      managedProjectIds: ids,
    };
    const includesSpy = vi.spyOn(Array.prototype, "includes");
    const weakSetSpy = vi.spyOn(WeakMap.prototype, "set");
    const setHasSpy = vi.spyOn(Set.prototype, "has");
    const results: [boolean, boolean, boolean][] = [];
    let includesCalls = 0;
    let weakSetCalls = 0;
    let setHasCalls = 0;
    try {
      for (let round = 0; round < 20; round += 1) {
        results.push([
          can(a, "project.manage", { projectId: "prj_0" }),
          can(a, "project.manage", { projectId: "prj_499" }),
          can(a, "project.manage", { projectId: "prj_500" }),
        ]);
      }
      includesCalls = includesSpy.mock.calls.length;
      weakSetCalls = weakSetSpy.mock.calls.filter(([key]) => key === ids).length;
      setHasCalls = setHasSpy.mock.calls.length;
    } finally {
      includesSpy.mockRestore();
      weakSetSpy.mockRestore();
      setHasSpy.mockRestore();
    }
    for (const [first, last, missing] of results) {
      expect(first).toBe(true);
      expect(last).toBe(true);
      expect(missing).toBe(false);
    }
    expect(includesCalls).toBe(0);
    expect(weakSetCalls).toBe(1);
    expect(setHasCalls).toBe(60);
  });
});

describe("custom images", () => {
  it("lets a project admin manage only images of managed projects and never approve", () => {
    const a = tenantAccess(me({ role: "member" }), tenant, projects)!;
    expect(can(a, "custom_images.view")).toBe(true);
    expect(can(a, "custom_image.manage")).toBe(false);
    expect(can(a, "custom_image.manage", { projectId: "prj_1" })).toBe(true);
    expect(can(a, "custom_image.manage", { projectId: "prj_2" })).toBe(false);
    expect(can(a, "custom_image.approve", { projectId: "prj_1" })).toBe(false);
  });

  it("lets a tenant admin manage tenant images and approve revisions", () => {
    const a = tenantAccess(me({ role: "tenant_admin" }), tenant, [])!;
    expect(can(a, "custom_image.manage")).toBe(true);
    expect(can(a, "custom_image.manage", { projectId: "prj_3" })).toBe(true);
    expect(can(a, "custom_image.approve")).toBe(true);
  });
});

describe("tenantAccess", () => {
  it("rejects non-members who are not super admins", () => {
    expect(tenantAccess(me(), tenant, [])).toBeNull();
  });

  it("marks the tenant view only when the super admin is not a tenant admin there", () => {
    expect(tenantAccess(me({ superAdmin: true }), tenant, [])!.viaPlatform).toBe(true);
    expect(
      tenantAccess(me({ superAdmin: true, role: "tenant_admin" }), tenant, [])!.viaPlatform,
    ).toBe(false);
    expect(tenantAccess(me({ superAdmin: true, role: "member" }), tenant, [])!.viaPlatform).toBe(
      true,
    );
  });

  it("freezes managedProjectIds on constructed TenantAccess", () => {
    const manyProjects = Array.from({ length: 10 }, (_, i) => ({
      id: `prj_${i}`,
      my_role: "project_admin" as const,
    }));
    const access = tenantAccess(me({ role: "member" }), tenant, manyProjects)!;
    expect(Object.isFrozen(access.managedProjectIds)).toBe(true);
    expect(can(access, "project.manage", { projectId: "prj_9" })).toBe(true);
    expect(can(access, "project.manage", { projectId: "prj_10" })).toBe(false);
  });
});

describe("tenantHome", () => {
  it.each([
    ["tenant admin", tenantAccess(me({ role: "tenant_admin" }), tenant, []), "dashboard"],
    ["project admin", tenantAccess(me({ role: "member" }), tenant, projects), "projects"],
    ["auditor", tenantAccess(me({ role: "auditor" }), tenant, []), "audit"],
    ["member", tenantAccess(me({ role: "member" }), tenant, []), null],
  ] as const)("%s", (_, access, want) => {
    expect(tenantHome(access!)).toBe(want);
  });
});

describe("landing", () => {
  it("sends super admins to the platform area", () => {
    expect(landing(me({ superAdmin: true, role: "tenant_admin" }))).toEqual({ area: "platform" });
  });

  it("prefers the last active tenant, then the first active one", () => {
    const m: Me = {
      ...me(),
      tenants: [
        { id: "tnt_s", slug: "sus", name: "S", role: "tenant_admin", status: "suspended" },
        { id: "tnt_b", slug: "beta", name: "B", role: "member", status: "active" },
        { id: "tnt_c", slug: "gamma", name: "C", role: "tenant_admin", status: "active" },
      ],
    };
    expect(landing(m)).toEqual({ area: "tenant", slug: "beta" });
    expect(landing({ ...m, last_tenant_id: "tnt_c" })).toEqual({ area: "tenant", slug: "gamma" });
    expect(landing({ ...m, last_tenant_id: "tnt_s" })).toEqual({ area: "tenant", slug: "beta" });
    expect(landing(me())).toBeNull();
  });

  it("skips tenants where a member manages no project", () => {
    const m: Me = {
      ...me(),
      last_tenant_id: "tnt_b",
      tenants: [
        {
          id: "tnt_b",
          slug: "beta",
          name: "B",
          role: "member",
          manages_projects: false,
          status: "active",
        },
        {
          id: "tnt_c",
          slug: "gamma",
          name: "C",
          role: "member",
          manages_projects: true,
          status: "active",
        },
      ],
    };
    expect(landing(m)).toEqual({ area: "tenant", slug: "gamma" });
  });

  it("falls back to the first active tenant when none can be managed", () => {
    const m: Me = {
      ...me(),
      tenants: [
        {
          id: "tnt_b",
          slug: "beta",
          name: "B",
          role: "member",
          manages_projects: false,
          status: "active",
        },
      ],
    };
    expect(landing(m)).toEqual({ area: "tenant", slug: "beta" });
  });

  it("lands a tenant_admin on a deleting tenant for recovery, but not an auditor or member", () => {
    const adminMe: Me = {
      ...me(),
      tenants: [
        { id: "tnt_d", slug: "del-co", name: "Del", role: "tenant_admin", status: "deleting" },
      ],
    };
    expect(landing(adminMe)).toEqual({ area: "tenant", slug: "del-co" });

    const auditorMe: Me = {
      ...me(),
      tenants: [{ id: "tnt_d", slug: "del-co", name: "Del", role: "auditor", status: "deleting" }],
    };
    expect(landing(auditorMe)).toBeNull();
  });
});

describe("membershipHasAdminAccess", () => {
  const base = { id: "tnt_a", slug: "acme", name: "Acme", status: "active" as const };
  it.each([
    { role: "tenant_admin" as const, manages: false, expected: true },
    { role: "auditor" as const, manages: false, expected: true },
    { role: "member" as const, manages: true, expected: true },
    { role: "member" as const, manages: false, expected: false },
    { role: "member" as const, manages: undefined, expected: true },
  ])("$role managing projects=$manages → $expected", ({ role, manages, expected }) => {
    expect(membershipHasAdminAccess({ ...base, role, manages_projects: manages })).toBe(expected);
  });
});

describe("needsProjectsForTenantAccess", () => {
  const base = { id: "tnt_a", slug: "acme", name: "Acme", status: "active" as const };
  it.each([
    {
      name: "super admin skips projects",
      user: me({ superAdmin: true }),
      membership: undefined,
      expected: false,
    },
    {
      name: "tenant admin skips projects",
      user: me({ role: "tenant_admin" }),
      membership: { ...base, role: "tenant_admin" as const, manages_projects: true },
      expected: false,
    },
    {
      name: "auditor without managed projects skips projects",
      user: me({ role: "auditor" }),
      membership: { ...base, role: "auditor" as const, manages_projects: false },
      expected: false,
    },
    {
      name: "auditor with managed projects fetches projects",
      user: me({ role: "auditor" }),
      membership: { ...base, role: "auditor" as const, manages_projects: true },
      expected: true,
    },
    {
      name: "auditor with omitted manages_projects conservatively fetches projects",
      user: me({ role: "auditor" }),
      membership: { ...base, role: "auditor" as const },
      expected: true,
    },
    {
      name: "member without managed projects skips projects",
      user: me({ role: "member" }),
      membership: { ...base, role: "member" as const, manages_projects: false },
      expected: false,
    },
    {
      name: "project admin member fetches projects",
      user: me({ role: "member" }),
      membership: { ...base, role: "member" as const, manages_projects: true },
      expected: true,
    },
    {
      name: "deleting tenant skips projects for non-super-admin",
      user: me({ role: "member" }),
      membership: {
        ...base,
        status: "deleting" as const,
        role: "member" as const,
        manages_projects: true,
      },
      expected: false,
    },
  ])("$name", ({ user, membership, expected }) => {
    expect(needsProjectsForTenantAccess(user, membership)).toBe(expected);
  });
});
