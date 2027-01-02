import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import * as capApi from "~/features/capabilities/api";
import { SkillDialog } from "~/features/capabilities/components/SkillDialog";
import { fillInput, renderWithQueryClient } from "~/test/render";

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

    await fillInput(
      user,
      await screen.findByLabelText("仓库链接或命令", {}, { timeout: 5000 }),
      "acme/skills",
    );
    await user.click(screen.getByRole("button", { name: "查找 Skill" }));

    await waitFor(() => expect(probeSpy).toHaveBeenCalledTimes(1));
    expect(await screen.findByText("Review PRs")).toBeVisible();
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
    await user.click(await screen.findByRole("tab", { name: "上传 zip" }, { timeout: 5000 }));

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
    await user.click(await screen.findByRole("tab", { name: "手动编写" }, { timeout: 5000 }));
    await fillInput(user, screen.getByLabelText("名称"), "release-notes");
    await fillInput(user, screen.getByLabelText("说明"), "Draft release notes");
    await fillInput(
      user,
      screen.getByLabelText("SKILL.md 内容（可选）"),
      "# Instructions\nBe concise.",
    );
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
    await user.click(await screen.findByRole("tab", { name: "市场" }, { timeout: 5000 }));

    expect(await screen.findByText("Acme Review")).toBeVisible();
    expect(listMarket).toHaveBeenCalled();
  });

  it("excludes already-created skills on partial git failure across select-all, toggle, and retry", async () => {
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
        { path: "skills/alpha", name: "Alpha", suggested_name: "alpha", description: "First" },
        { path: "skills/beta", name: "Beta", suggested_name: "beta", description: "Second" },
        { path: "skills/gamma", name: "Gamma", suggested_name: "gamma", description: "Third" },
      ],
      truncated: false,
    });
    const importSpy = vi
      .spyOn(capApi, "batchImportSkills")
      .mockResolvedValueOnce({
        items: [
          { path: "skills/alpha", name: "alpha", status: "created", skill_id: "skl_a" },
          { path: "skills/beta", name: "beta", status: "failed", error: "invalid SKILL.md" },
          { path: "skills/gamma", name: "gamma", status: "failed", error: "scan failed" },
        ],
      })
      .mockResolvedValueOnce({
        items: [
          { path: "skills/beta", name: "beta-fixed", status: "created", skill_id: "skl_b" },
          { path: "skills/gamma", name: "gamma", status: "failed", error: "still broken" },
        ],
      })
      .mockResolvedValueOnce({
        items: [
          { path: "skills/gamma", name: "gamma-fixed", status: "created", skill_id: "skl_c" },
        ],
      });
    const onClose = vi.fn();

    renderWithQueryClient(<SkillDialog tenant="acme" initial={null} onClose={onClose} />);

    await fillInput(
      user,
      await screen.findByLabelText("仓库链接或命令", {}, { timeout: 5000 }),
      "acme/skills",
    );
    await user.click(screen.getByRole("button", { name: "查找 Skill" }));
    await screen.findByText("skills/alpha");

    await user.click(screen.getByRole("button", { name: "导入 3 个 Skill" }));
    await waitFor(() => expect(importSpy).toHaveBeenCalledTimes(1));
    expect(onClose).not.toHaveBeenCalled();

    expect(screen.getByRole("button", { name: "取消全选" })).toBeVisible();

    const alphaCheckbox = screen.getByRole("checkbox", { name: /Alpha/ });
    expect(alphaCheckbox).toHaveAttribute("aria-disabled", "true");
    await user.click(alphaCheckbox);
    expect(alphaCheckbox).not.toBeChecked();

    await user.click(screen.getByRole("button", { name: "取消全选" }));
    expect(screen.getByRole("checkbox", { name: /Beta/ })).not.toBeChecked();
    expect(screen.getByRole("checkbox", { name: /Gamma/ })).not.toBeChecked();
    await user.click(screen.getByRole("button", { name: "全选可导入项" }));
    expect(screen.getByRole("checkbox", { name: /Alpha/ })).not.toBeChecked();
    expect(screen.getByRole("checkbox", { name: /Beta/ })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: /Gamma/ })).toBeChecked();
    expect(screen.getByRole("button", { name: "取消全选" })).toBeVisible();

    const betaName = screen.getByLabelText("Beta 导入后的名称");
    await user.clear(betaName);
    await fillInput(user, betaName, "beta-fixed");
    await user.click(screen.getByRole("button", { name: "导入 2 个 Skill" }));

    await waitFor(() => expect(importSpy).toHaveBeenCalledTimes(2));
    expect(importSpy.mock.calls[1]?.[0]).toMatchObject({
      kind: "git",
      body: {
        items: [
          { path: "skills/beta", name: "beta-fixed", description: "Second" },
          { path: "skills/gamma", name: "gamma", description: "Third" },
        ],
      },
    });
    expect(screen.getByRole("checkbox", { name: /Alpha/ })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    expect(screen.getByRole("checkbox", { name: /Beta/ })).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByRole("button", { name: "取消全选" })).toBeVisible();

    const gammaName = screen.getByLabelText("Gamma 导入后的名称");
    await user.clear(gammaName);
    await fillInput(user, gammaName, "gamma-fixed");
    await user.click(screen.getByRole("button", { name: "导入 1 个 Skill" }));

    await waitFor(() => expect(importSpy).toHaveBeenCalledTimes(3));
    expect(importSpy.mock.calls[2]?.[0]).toMatchObject({
      kind: "git",
      body: {
        items: [{ path: "skills/gamma", name: "gamma-fixed", description: "Third" }],
      },
    });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("excludes already-created skills on partial zip failure across select-all and retry", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [] });
    const sha = "c".repeat(64);
    vi.spyOn(capApi, "probeSkillSource").mockResolvedValue({
      source: { type: "zip", sha256: sha },
      candidates: [
        { path: "alpha", name: "Alpha", suggested_name: "alpha", description: "Zip alpha" },
        { path: "beta", name: "Beta", suggested_name: "beta", description: "Zip beta" },
      ],
      truncated: false,
    });
    const importSpy = vi
      .spyOn(capApi, "batchImportSkills")
      .mockResolvedValueOnce({
        items: [
          { path: "alpha", name: "alpha", status: "created", skill_id: "skl_za" },
          { path: "beta", name: "beta", status: "failed", error: "bad zip entry" },
        ],
      })
      .mockResolvedValueOnce({
        items: [{ path: "beta", name: "beta-zip", status: "created", skill_id: "skl_zb" }],
      });
    const onClose = vi.fn();

    renderWithQueryClient(<SkillDialog tenant="acme" initial={null} onClose={onClose} />);
    await user.click(await screen.findByRole("tab", { name: "上传 zip" }, { timeout: 5000 }));

    const file = new File(["PK\x03\x04"], "bundle.zip", { type: "application/zip" });
    await user.upload(screen.getByLabelText("选择 zip 文件"), file);
    await screen.findByText("Zip alpha");

    await user.click(screen.getByRole("button", { name: "导入 2 个 Skill" }));
    await waitFor(() => expect(importSpy).toHaveBeenCalledTimes(1));
    expect(onClose).not.toHaveBeenCalled();

    expect(screen.getByRole("button", { name: "取消全选" })).toBeVisible();
    await user.click(screen.getByRole("button", { name: "取消全选" }));
    await user.click(screen.getByRole("button", { name: "全选可导入项" }));
    expect(screen.getByRole("checkbox", { name: /Alpha/ })).not.toBeChecked();
    expect(screen.getByRole("checkbox", { name: /Beta/ })).toBeChecked();
    expect(screen.getByRole("button", { name: "取消全选" })).toBeVisible();

    const betaName = screen.getByLabelText("Beta 导入后的名称");
    await user.clear(betaName);
    await fillInput(user, betaName, "beta-zip");
    await user.click(screen.getByRole("button", { name: "导入 1 个 Skill" }));

    await waitFor(() => expect(importSpy).toHaveBeenCalledTimes(2));
    expect(importSpy.mock.calls[1]?.[0]).toMatchObject({
      kind: "zip",
      meta: {
        expected_sha256: sha,
        items: [{ path: "beta", name: "beta-zip", description: "Zip beta" }],
      },
    });
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
