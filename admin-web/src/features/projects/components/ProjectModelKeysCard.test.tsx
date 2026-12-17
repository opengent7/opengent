import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import * as access from "~/features/access/useCan";
import { ProjectModelKeysCard } from "~/features/projects/components/ProjectModelKeysCard";

type Project = components["schemas"]["Project"];

const PROJECT = {
  id: "prj_web",
  slug: "web",
  name: "Web",
  description: "",
  status: "active",
  created_at: "2026-10-24T08:00:00Z",
  member_count: 2,
  instance_count: 0,
} as Project;

afterEach(() => vi.restoreAllMocks());

function setup(project: Project, canEdit: boolean, allowVirtualKeys = true) {
  vi.spyOn(access, "useCan").mockReturnValue(canEdit);
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      allow_model_virtual_keys: allowVirtualKeys,
      model_virtual_key_issuers: "project_admins",
    },
  } as components["schemas"]["Tenant"]);
  const update = vi
    .spyOn(api.projects, "update")
    .mockResolvedValue({ ...project, model_key_issuers: "project_admins" });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ProjectModelKeysCard tenant="acme" project={project} />
    </QueryClientProvider>,
  );
  return { update };
}

it("follows the tenant policy by default and saves an override", async () => {
  const user = userEvent.setup();
  const { update } = setup(PROJECT, true);
  const select = screen.getByRole("combobox", { name: "谁能签发" });
  await waitFor(() => expect(select).toHaveTextContent("跟随租户策略（只限项目管理员）"));
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.click(select);
  await user.click(await screen.findByRole("option", { name: "项目的任何成员（默认）" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { project: "prj_web" },
      body: { model_key_issuers: "all_members" },
    }),
  );
});

it("is read-only for members who can't manage the project", () => {
  setup({ ...PROJECT, model_key_issuers: "project_admins" }, false);
  expect(screen.getByRole("combobox", { name: "谁能签发" })).toHaveAttribute("data-disabled");
  expect(screen.queryByRole("button", { name: "保存" })).toBeNull();
});

it("hides when virtual keys are disabled at tenant level and project inherits", async () => {
  setup(PROJECT, true, false);
  await waitFor(() => expect(screen.queryByTestId("project-model-keys")).toBeNull());
});

it("disables loosening to all_members for project admins when tenant restricts issuers and disallows loosening", async () => {
  const user = userEvent.setup();
  vi.spyOn(access, "useCan").mockImplementation((action) => action === "project.manage");
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      allow_model_virtual_keys: true,
      model_virtual_key_issuers: "project_admins",
      model_virtual_key_project_admins_loosen: false,
    },
  } as components["schemas"]["Tenant"]);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ProjectModelKeysCard tenant="acme" project={PROJECT} />
    </QueryClientProvider>,
  );

  const select = screen.getByRole("combobox", { name: "谁能签发" });
  await waitFor(() => expect(select).toHaveTextContent("跟随租户策略（只限项目管理员）"));
  await user.click(select);
  const allMembersOpt = await screen.findByRole("option", { name: "项目的任何成员（默认）" });
  expect(allMembersOpt).toHaveAttribute("aria-disabled", "true");
});
