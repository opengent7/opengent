import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import * as capApi from "~/features/capabilities/api";
import { VersionDialog } from "~/features/capabilities/components/VersionDialog";
import { fillInput, renderWithQueryClient } from "~/test/render";

vi.mock("~/features/access/useCan", () => ({
  useCan: () => false,
}));

afterEach(() => {
  vi.restoreAllMocks();
});

describe("VersionDialog git validation", () => {
  it("marks candidate picker and path invalid instead of valid HTTPS URL when quick probe finds multiple ambiguous skills", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [] });
    vi.spyOn(capApi, "probeSkillSource").mockResolvedValue({
      source: {
        type: "git",
        url: "https://github.com/acme/skills.git",
        ref: "main",
        commit: "a".repeat(40),
      },
      candidates: [
        { path: "skills/alpha", name: "alpha", suggested_name: "alpha", description: "Alpha" },
        { path: "skills/beta", name: "beta", suggested_name: "beta", description: "Beta" },
      ],
      truncated: false,
    });

    renderWithQueryClient(
      <VersionDialog
        tenant="acme"
        kind="skill"
        id="skl_1"
        name="custom-skill"
        invalidate={[]}
        onClose={vi.fn()}
      />,
    );

    await user.click(screen.getByRole("tab", { name: "Git 仓库" }));
    await fillInput(user, screen.getByLabelText("从链接或命令填入（可选）"), "acme/skills");
    await user.click(screen.getByRole("button", { name: "填入" }));

    const urlField = (await screen.findByLabelText("仓库地址")).closest("[data-slot='field']");
    const pathField = screen.getByLabelText("子目录（可选）").closest("[data-slot='field']");
    const pickerField = screen
      .getByText("选择仓库中的 Skill", { selector: "label" })
      .closest("[data-slot='field']");

    await waitFor(() => {
      expect(screen.getByLabelText("仓库地址")).toHaveValue("https://github.com/acme/skills.git");
    });
    expect(urlField).not.toHaveAttribute("data-invalid", "true");
    expect(pathField).toHaveAttribute("data-invalid", "true");
    expect(pickerField).toHaveAttribute("data-invalid", "true");
    expect(screen.getByRole("button", { name: "上传" })).toBeDisabled();

    await fillInput(user, screen.getByLabelText("子目录（可选）"), "skills/alpha");
    expect(pathField).not.toHaveAttribute("data-invalid", "true");
    expect(pickerField).not.toHaveAttribute("data-invalid", "true");
    expect(screen.getByRole("button", { name: "上传" })).toBeEnabled();
  });

  it("marks the URL field invalid when the URL itself is not HTTPS", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [] });

    renderWithQueryClient(
      <VersionDialog
        tenant="acme"
        kind="skill"
        id="skl_1"
        name="custom-skill"
        invalidate={[]}
        onClose={vi.fn()}
      />,
    );

    await user.click(screen.getByRole("tab", { name: "Git 仓库" }));
    const urlInput = screen.getByLabelText("仓库地址");
    await fillInput(user, urlInput, "http://insecure.example.com/repo.git");

    expect(urlInput.closest("[data-slot='field']")).toHaveAttribute("data-invalid", "true");
    expect(screen.getByRole("button", { name: "上传" })).toBeDisabled();
  });
});
