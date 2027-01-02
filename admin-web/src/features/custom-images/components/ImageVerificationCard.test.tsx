import "~/i18n";
import { fillInput } from "~/test/render";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { CustomImage } from "~/features/custom-images/api";
import { ImageSettingsCard } from "~/features/custom-images/components/ImageSettingsCard";
import { i18n } from "~/i18n";

const NOW = "2026-10-23T08:00:00Z";

const PROJECT_IMAGE: CustomImage = {
  id: "cim_proj",
  key: "py-dev",
  name: "Python Dev",
  description: "",
  scope: "project",
  project_id: "prj_1",
  status: "active",
  latest_revision: 1,
  pending_revisions: 0,
  auto_rebuild: true,
  allowed_project_ids: [],
  verification: {},
  created_at: NOW,
  updated_at: NOW,
};

const TENANT_IMAGE: CustomImage = {
  id: "cim_tenant",
  key: "base-go",
  name: "Base Go",
  description: "Go runtime",
  scope: "tenant",
  status: "active",
  latest_revision: 1,
  pending_revisions: 0,
  auto_rebuild: true,
  allowed_project_ids: [],
  verification: {},
  created_at: NOW,
  updated_at: NOW,
};

afterEach(() => vi.restoreAllMocks());

function renderCard(image = PROJECT_IMAGE, readOnly = false) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <ImageSettingsCard tenant="acme" image={image} readOnly={readOnly} />
    </QueryClientProvider>,
  );
}

describe("ImageSettingsCard (unified metadata + verification)", () => {
  it("allows setting verification instance_class on project-scoped images without picking an owner", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.projects, "listMembers").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    const listClasses = vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
      items: [
        {
          id: "icl_1",
          key: "large-4c8g",
          name: "Large",
          cpu_millis: 4000,
          memory_bytes: 8 * 1024 ** 3,
          disk_bytes: 40 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker"],
          allowed_project_ids: [],
          default: false,
        },
      ],
    });
    const update = vi.spyOn(api.customImages, "update").mockResolvedValue(PROJECT_IMAGE);

    renderCard();
    const classSelect = await screen.findByRole("combobox", {
      name: i18n.t("customImages:verification.instanceClass"),
    });
    await waitFor(() => expect(classSelect).toBeEnabled());
    expect(listClasses).toHaveBeenCalledWith({
      query: { project_id: "prj_1" },
      headers: { "X-OpenGent-Tenant": "acme" },
      signal: expect.any(AbortSignal),
    });

    await user.click(classSelect);
    await user.click(await screen.findByRole("option", { name: "Large (large-4c8g)" }));

    const saveBtn = screen.getByRole("button", { name: "保存" });
    expect(saveBtn).toBeEnabled();
    await user.click(saveBtn);

    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { custom_image: "cim_proj" },
        body: {
          name: "Python Dev",
          description: "",
          auto_rebuild: true,
          verification: { instance_class: "large-4c8g" },
        },
      }),
    );
  });

  it("reacts verification project options live to draft allowed_project_ids, shows ownerRequired error, and saves both in one PATCH", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [
        { id: "prj_1", name: "Alpha", slug: "alpha", status: "active" },
        { id: "prj_2", name: "Beta", slug: "beta", status: "active" },
      ],
    } as never);
    vi.spyOn(api.projects, "listMembers").mockResolvedValue({
      items: [
        { user_id: "usr_1", name: "Alice", email: "alice@example.com", role: "project_admin" },
      ],
    } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({
      items: [{ user_id: "usr_1", name: "Alice", email: "alice@example.com", status: "active" }],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
    const update = vi.spyOn(api.customImages, "update").mockResolvedValue({
      ...TENANT_IMAGE,
      name: "Base Go 2",
      allowed_project_ids: ["prj_1"],
      verification: { project_id: "prj_1", owner_id: "usr_1" },
    });

    renderCard(TENANT_IMAGE);

    const nameInput = await screen.findByLabelText(i18n.t("customImages:fields.name"));
    await user.clear(nameInput);
    await fillInput(user, nameInput, "Base Go 2");

    await user.click(screen.getByRole("button", { name: "指定项目" }));
    await user.click(await screen.findByRole("checkbox", { name: /Alpha/ }));

    const verProject = screen.getByRole("combobox", {
      name: i18n.t("customImages:verification.project"),
    });
    await user.click(verProject);
    expect(await screen.findByRole("option", { name: "Alpha" })).toBeVisible();
    expect(screen.queryByRole("option", { name: "Beta" })).toBeNull();
    await user.click(screen.getByRole("option", { name: "Alpha" }));

    expect(
      await screen.findByText(i18n.t("customImages:verification.ownerRequired")),
    ).toBeVisible();
    expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();

    const ownerSelect = screen.getByRole("combobox", {
      name: i18n.t("customImages:verification.owner"),
    });
    await waitFor(() => expect(ownerSelect).toBeEnabled());
    await user.click(ownerSelect);
    await user.click(await screen.findByRole("option", { name: /Alice/ }));

    const saveBtn = screen.getByRole("button", { name: "保存" });
    expect(saveBtn).toBeEnabled();
    await user.click(saveBtn);

    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { custom_image: "cim_tenant" },
      body: {
        name: "Base Go 2",
        description: "Go runtime",
        auto_rebuild: true,
        allowed_project_ids: ["prj_1"],
        verification: { project_id: "prj_1", owner_id: "usr_1" },
      },
    });
  });

  it("skips tenantProjectsQuery for project-scoped images whose verification project is locked", async () => {
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.projects, "listMembers").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);

    renderCard(PROJECT_IMAGE);
    expect(await screen.findByLabelText("名称")).toHaveValue("Python Dev");
    expect(listProjects).not.toHaveBeenCalled();
  });
});
