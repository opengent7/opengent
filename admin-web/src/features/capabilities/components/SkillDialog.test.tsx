import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import * as capApi from "~/features/capabilities/api";
import { SkillDialog } from "~/features/capabilities/components/SkillDialog";
import { renderWithQueryClient } from "~/test/render";

vi.mock("~/features/access/useCan", () => ({
  useCan: () => false,
}));

afterEach(() => {
  vi.restoreAllMocks();
});

describe("SkillDialog 4-tab creation", () => {
  it("probes a Git URL source and batch imports selected skills", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [] });
    const probeSpy = vi.spyOn(capApi, "probeSkillSource").mockResolvedValue({
      source: {
        type: "git",
        url: "https://github.com/acme/skills.git",
        ref: "main",
        commit: "a".repeat(40),
      },
      candidates: [
        {
          path: "skills/review",
          name: "code-review",
          suggested_name: "code-review",
          description: "Review PRs",
        },
        {
          path: "skills/test",
          name: "unit-test",
          suggested_name: "unit-test",
          description: "Write tests",
          conflict: true,
        },
      ],
      truncated: false,
    });
    const importSpy = vi.spyOn(capApi, "batchImportSkills").mockResolvedValue({
      items: [
        {
          path: "skills/review",
          name: "code-review",
          status: "created",
          skill_id: "skl_1",
          version_id: "skv_1",
        },
      ],
    });
    const onClose = vi.fn();

    renderWithQueryClient(<SkillDialog tenant="acme" initial={null} onClose={onClose} />);

    await user.type(screen.getByLabelText("仓库链接或命令"), "acme/skills");
    await user.click(screen.getByRole("button", { name: "查找 Skill" }));

    await waitFor(() => expect(probeSpy).toHaveBeenCalledTimes(1));
    expect(await screen.findByText("Review PRs")).toBeVisible();
    // Non-conflicting skill is pre-selected; conflicting skill is unchecked by default.
    expect(screen.getByRole("checkbox", { name: "code-review" })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "unit-test" })).not.toBeChecked();

    await user.click(screen.getByRole("button", { name: "导入 1 个 Skill" }));
    await waitFor(() => expect(importSpy).toHaveBeenCalledTimes(1));
    expect(importSpy.mock.calls[0]?.[0]).toMatchObject({
      kind: "git",
      body: {
        scope: "tenant",
        source: {
          url: "https://github.com/acme/skills.git",
          commit: "a".repeat(40),
        },
        items: [{ path: "skills/review", name: "code-review", description: "Review PRs" }],
      },
    });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("probes an uploaded zip and passes expected_sha256 on batch import", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [] });
    const sha = "b".repeat(64);
    const probeSpy = vi.spyOn(capApi, "probeSkillSource").mockResolvedValue({
      source: { type: "zip", sha256: sha },
      candidates: [
        {
          path: ".",
          name: "my-zip-skill",
          suggested_name: "my-zip-skill",
          description: "From zip",
        },
      ],
      truncated: false,
    });
    const importSpy = vi.spyOn(capApi, "batchImportSkills").mockResolvedValue({
      items: [{ path: ".", name: "my-zip-skill", status: "created", skill_id: "skl_z" }],
    });
    const onClose = vi.fn();

    renderWithQueryClient(<SkillDialog tenant="acme" initial={null} onClose={onClose} />);
    await user.click(screen.getByRole("tab", { name: "上传 Zip" }));

    const file = new File(["PK\x03\x04"], "bundle.zip", { type: "application/zip" });
    await user.upload(screen.getByLabelText("选择 zip 文件"), file);

    await waitFor(() => expect(probeSpy).toHaveBeenCalledTimes(1));
    expect(await screen.findByText("From zip")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "导入 1 个 Skill" }));
    await waitFor(() => expect(importSpy).toHaveBeenCalledTimes(1));
    expect(importSpy.mock.calls[0]?.[0]).toMatchObject({
      kind: "zip",
      meta: {
        scope: "tenant",
        expected_sha256: sha,
        items: [{ path: ".", name: "my-zip-skill", description: "From zip" }],
      },
    });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("creates a skill in one step with inline SKILL.md content from Manual tab", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [] });
    const createSpy = vi.spyOn(api.skills, "create").mockResolvedValue({
      id: "skl_manual",
      scope: "tenant",
      name: "release-notes",
      description: "Draft release notes",
      applicable_agents: [],
      status: "active",
      mode: "default",
      current_version: 1,
      created_by: "usr_1",
      created_at: "2026-12-09T00:00:00Z",
      updated_at: "2026-12-09T00:00:00Z",
    });

    renderWithQueryClient(<SkillDialog tenant="acme" initial={null} onClose={vi.fn()} />);
    await user.click(screen.getByRole("tab", { name: "手动新建" }));
    await user.type(screen.getByLabelText("名称"), "release-notes");
    await user.type(screen.getByLabelText("说明"), "Draft release notes");
    await user.type(screen.getByLabelText("SKILL.md 内容（可选）"), "# Instructions\nBe concise.");
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(createSpy).toHaveBeenCalledTimes(1));
    expect(createSpy.mock.calls[0]?.[0]?.body).toMatchObject({
      name: "release-notes",
      description: "Draft release notes",
      content: "# Instructions\nBe concise.",
    });
  });

  it("shows marketplace search inside the Market tab", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [] });
    const listMarket = vi.spyOn(api.capabilities, "listMarketplace").mockResolvedValue({
      items: [
        {
          id: "skill:acme/review",
          kind: "skill",
          suggested_name: "review",
          title: "Acme Review",
          description: "Automated code review",
          installed: false,
        },
      ],
      categories: [],
      total: 1,
      counts: { mcp: 0, skill: 1, plugin: 0 },
      source: "offline",
      degraded: false,
    });

    renderWithQueryClient(<SkillDialog tenant="acme" initial={null} onClose={vi.fn()} />);
    await user.click(screen.getByRole("tab", { name: "市场搜索" }));

    expect(await screen.findByText("Acme Review")).toBeVisible();
    expect(listMarket).toHaveBeenCalled();
  });
});
