import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import * as capApi from "~/features/capabilities/api";
import {
  RepoSkillsInstallDialog,
  type SkillRepoGroup,
} from "~/features/capabilities/components/RepoSkillsInstallDialog";
import { renderWithQueryClient } from "~/test/render";

vi.mock("~/features/access/useCan", () => ({
  useCan: () => false,
}));

afterEach(() => {
  vi.restoreAllMocks();
});

const REPO_GROUP: SkillRepoGroup = {
  kind: "repo",
  repo: "acme/skills",
  totalInstalls: 100,
  items: [
    {
      id: "skill:acme/alpha",
      kind: "skill",
      skill_id: "alpha",
      suggested_name: "alpha",
      title: "Alpha",
      description: "First skill",
      installed: false,
    },
    {
      id: "skill:acme/beta",
      kind: "skill",
      skill_id: "beta",
      suggested_name: "beta",
      title: "Beta",
      description: "Second skill",
      installed: false,
    },
  ],
};

describe("RepoSkillsInstallDialog", () => {
  it("blocks install when selected skills share a duplicate target name", async () => {
    const user = userEvent.setup();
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
      ],
      truncated: false,
    });
    const importSpy = vi.spyOn(capApi, "batchImportSkills");

    renderWithQueryClient(
      <RepoSkillsInstallDialog tenant="acme" group={REPO_GROUP} onClose={vi.fn()} />,
    );

    await screen.findByText("skills/beta");
    const betaName = screen.getByLabelText("Beta 导入后的名称");
    await user.clear(betaName);
    await user.type(betaName, "alpha");

    expect(screen.getByText(/所选 Skill 的名称重复/)).toBeVisible();
    expect(screen.getByRole("button", { name: "导入 2 个 Skill" })).toBeDisabled();
    expect(importSpy).not.toHaveBeenCalled();
  });

  it("disables already-created skills on partial failure and excludes them from select-all and retry", async () => {
    const user = userEvent.setup();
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
      ],
      truncated: false,
    });
    const importSpy = vi
      .spyOn(capApi, "batchImportSkills")
      .mockResolvedValueOnce({
        items: [
          { path: "skills/alpha", name: "alpha", status: "created", skill_id: "skl_a" },
          { path: "skills/beta", name: "beta", status: "failed", error: "invalid SKILL.md" },
        ],
      })
      .mockResolvedValueOnce({
        items: [{ path: "skills/beta", name: "beta-fixed", status: "created", skill_id: "skl_b" }],
      });
    const onClose = vi.fn();
    const onInstalled = vi.fn();

    renderWithQueryClient(
      <RepoSkillsInstallDialog
        tenant="acme"
        group={REPO_GROUP}
        onClose={onClose}
        onInstalled={onInstalled}
      />,
    );

    await screen.findByText("skills/alpha");
    await user.click(screen.getByRole("button", { name: "导入 2 个 Skill" }));

    await waitFor(() => expect(importSpy).toHaveBeenCalledTimes(1));
    expect(onClose).not.toHaveBeenCalled();
    const alphaCheckbox = screen.getByRole("checkbox", { name: /Alpha/ });
    expect(alphaCheckbox).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByText("已导入")).toBeVisible();
    expect(screen.getByText("invalid SKILL.md")).toBeVisible();

    await user.click(alphaCheckbox);
    expect(alphaCheckbox).not.toBeChecked();

    await user.click(screen.getByRole("button", { name: "取消全选" }));
    expect(screen.getByRole("checkbox", { name: /Beta/ })).not.toBeChecked();

    await user.click(screen.getByRole("button", { name: "全选可导入项" }));
    expect(screen.getByRole("checkbox", { name: /Alpha/ })).not.toBeChecked();
    expect(screen.getByRole("checkbox", { name: /Beta/ })).toBeChecked();
    expect(screen.getByRole("button", { name: "取消全选" })).toBeVisible();

    const betaName = screen.getByLabelText("Beta 导入后的名称");
    await user.clear(betaName);
    await user.type(betaName, "beta-fixed");
    await user.click(screen.getByRole("button", { name: "导入 1 个 Skill" }));

    await waitFor(() => expect(importSpy).toHaveBeenCalledTimes(2));
    expect(importSpy.mock.calls[1]?.[0]).toMatchObject({
      kind: "git",
      body: {
        items: [{ path: "skills/beta", name: "beta-fixed", description: "Second" }],
      },
    });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onInstalled).toHaveBeenCalledTimes(1);
  });

  it("validates duplicates and tracks created items in marketplace fallback mode", async () => {
    const user = userEvent.setup();
    vi.spyOn(capApi, "probeSkillSource").mockRejectedValue(new Error("probe unavailable"));
    const installSpy = vi
      .spyOn(api.capabilities, "installMarketplaceItem")
      .mockResolvedValueOnce({
        kind: "skill",
        resource_id: "skl_a",
        name: "alpha",
        status: "active",
      })
      .mockRejectedValueOnce(new Error("temporary error"));

    const { queryClient } = renderWithQueryClient(
      <RepoSkillsInstallDialog tenant="acme" group={REPO_GROUP} onClose={vi.fn()} />,
    );
    const key = capApi.marketplaceQuery("acme", { kind: "skill" }).queryKey;
    queryClient.setQueryData(key, {} as never);
    await screen.findByText(/probe unavailable/);
    await user.click(screen.getByRole("button", { name: "导入 2 个 Skill" }));

    await waitFor(() => expect(installSpy).toHaveBeenCalledTimes(2));
    expect(screen.getByRole("checkbox", { name: /Alpha/ })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    expect(screen.getByText("temporary error")).toBeVisible();
    expect(queryClient.getQueryState(key)?.isInvalidated).toBe(true);
  });
});
