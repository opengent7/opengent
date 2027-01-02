import type { components } from "@opengent/sdk";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { SecretDialog } from "~/features/config/components/SecretDialog";
import { SecretsTable } from "~/features/config/components/SecretsTable";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

describe("SecretDialog direct-injection risk disclosure", () => {
  it("shows readability risk notice for env and file secrets and hides it for api_key", async () => {
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      security_policy: {
        min_sandbox_level: "standard",
        allow_member_capabilities: true,
        instance_model_gateway: false,
      },
    } as components["schemas"]["Tenant"]);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });

    const user = userEvent.setup();
    renderWithQueryClient(
      <SecretDialog tenant="acme" scope="tenant" initial={null} onClose={vi.fn()} />,
    );

    expect(screen.getByTestId("secret-direct-injection-warning")).toBeVisible();
    expect(screen.getByText(i18n.t("config:secrets.directInjectionRiskTitle"))).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("config:secrets.types.file") }));
    expect(screen.getByTestId("secret-direct-injection-warning")).toBeVisible();

    const apiKeyBtn = await screen.findByRole("button", {
      name: i18n.t("config:secrets.types.api_key"),
    });
    await user.click(apiKeyBtn);
    expect(screen.queryByTestId("secret-direct-injection-warning")).toBeNull();
  });
});

describe("SecretsTable project query gating", () => {
  it("skips api.projects.list when tenant secrets have empty allowed_project_ids or projectId is passed", async () => {
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.secrets, "list").mockResolvedValue({
      items: [
        {
          id: "sec_1",
          scope: "tenant",
          name: "GitHub Token",
          type: "env",
          env_name: "GH_TOKEN",
          file_name: "",
          description: "",
          allowed_project_ids: [],
          last4: "1234",
          created_by: "usr_1",
          created_at: "2026-10-01T00:00:00Z",
          updated_at: "2026-10-01T00:00:00Z",
        },
      ],
    } as never);

    const { unmount } = renderWithQueryClient(<SecretsTable tenant="acme" scope="tenant" />);
    expect(await screen.findByText("GitHub Token")).toBeVisible();
    await new Promise((r) => setTimeout(r, 30));
    expect(listProjects).not.toHaveBeenCalled();
    unmount();

    vi.spyOn(api.secrets, "list").mockResolvedValue({
      items: [
        {
          id: "sec_2",
          scope: "project",
          project_id: "prj_1",
          name: "Project Token",
          type: "env",
          env_name: "PROJ_TOKEN",
          file_name: "",
          description: "",
          allowed_project_ids: ["prj_1"],
          last4: "5678",
          created_by: "usr_1",
          created_at: "2026-10-01T00:00:00Z",
          updated_at: "2026-10-01T00:00:00Z",
        },
      ],
    } as never);
    renderWithQueryClient(<SecretsTable tenant="acme" scope="project" projectId="prj_1" />);
    expect(await screen.findByText("Project Token")).toBeVisible();
    await new Promise((r) => setTimeout(r, 30));
    expect(listProjects).not.toHaveBeenCalled();
  });
});
