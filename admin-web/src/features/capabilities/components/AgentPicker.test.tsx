import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import * as access from "~/features/access/useCan";
import {
  AGENT_KINDS,
  AgentPicker,
  type AgentKind,
} from "~/features/capabilities/components/AgentPicker";
import { SkillDialog } from "~/features/capabilities/components/SkillDialog";
import { renderWithQueryClient } from "~/test/render";

type TenantProvider = components["schemas"]["TenantProvider"];

vi.mock("~/features/access/useCan", () => ({
  useCan: vi.fn(() => true),
}));

afterEach(() => {
  vi.restoreAllMocks();
  vi.mocked(access.useCan).mockReset().mockReturnValue(true);
});

function makeProvider(
  overrides: Partial<TenantProvider> & Pick<TenantProvider, "driver" | "display_name" | "category">,
): TenantProvider {
  return {
    preinstalled_by_default: true,
    default_enabled: false,
    enabled: false,
    configured: true,
    supported_protocols: [],
    available_protocols: [],
    provider_available: true,
    supports_personal_login: true,
    personal_login_allowed: false,
    lock_fields: [],
    ...overrides,
  };
}

const TENANT_PROVIDERS: TenantProvider[] = [
  makeProvider({
    driver: "claudeAgent",
    agent_key: "claude-code",
    display_name: "Claude Code",
    category: "gateway",
    enabled: true,
    default_enabled: true,
  }),
  makeProvider({
    driver: "codex",
    agent_key: "codex",
    display_name: "Codex",
    category: "gateway",
    enabled: true,
    default_enabled: true,
  }),
  makeProvider({
    driver: "opencode",
    agent_key: "opencode",
    display_name: "OpenCode",
    category: "gateway",
    enabled: false,
  }),
  makeProvider({
    driver: "pi",
    agent_key: "pi",
    display_name: "Pi",
    category: "gateway",
    enabled: true,
  }),
  makeProvider({
    driver: "acpRegistry",
    acp_key: "qwen-code",
    agent_key: "qwen-code",
    display_name: "Qwen Code",
    category: "acp",
    enabled: true,
  }),
  makeProvider({
    driver: "antigravity",
    agent_key: "antigravity",
    display_name: "Antigravity",
    category: "hybrid",
    enabled: true,
  }),
  makeProvider({
    driver: "cursor",
    display_name: "Cursor",
    category: "account_only",
    preinstalled_by_default: false,
    enabled: false,
  }),
  makeProvider({
    driver: "kiro",
    display_name: "Kiro",
    category: "account_only",
    preinstalled_by_default: false,
    enabled: true,
  }),
];

describe("AgentPicker aligned with tenant provider policy", () => {
  it("shows enabled providers from tenant policy and collapses disabled ones for skills", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.providers, "listTenant").mockResolvedValue({ items: TENANT_PROVIDERS });
    const onChange = vi.fn();

    renderWithQueryClient(
      <AgentPicker
        tenant="acme"
        capability="skill"
        idPrefix="skill-agent"
        value={[]}
        onChange={onChange}
      />,
    );

    await waitFor(() => {
      expect(screen.queryByRole("checkbox", { name: "OpenCode" })).not.toBeInTheDocument();
    });

    for (const label of ["Claude Code", "Codex", "Pi", "Qwen Code", "Antigravity"]) {
      expect(screen.getByRole("checkbox", { name: label })).toBeVisible();
    }
    expect(screen.queryByRole("checkbox", { name: "Cursor" })).not.toBeInTheDocument();
    expect(screen.queryByText("暂未同步")).not.toBeInTheDocument();
    expect(screen.getByText(/已启用但暂不支持能力自动下发的 T3 Provider：Kiro/)).toBeVisible();

    await user.click(screen.getByRole("button", { name: "显示未启用的 Agent（2）" }));
    expect(screen.getByRole("checkbox", { name: "OpenCode" })).toBeVisible();
    expect(screen.getByRole("checkbox", { name: "Cursor" })).toBeVisible();

    await user.click(screen.getByRole("checkbox", { name: "Pi" }));
    expect(onChange).toHaveBeenCalledWith(["pi"]);
  });

  it("keeps already-selected disabled agents visible with a disabled badge", async () => {
    vi.spyOn(api.providers, "listTenant").mockResolvedValue({ items: TENANT_PROVIDERS });

    renderWithQueryClient(
      <AgentPicker
        tenant="acme"
        capability="skill"
        idPrefix="skill-agent"
        value={["opencode"]}
        onChange={vi.fn()}
      />,
    );

    await waitFor(() => {
      expect(screen.getByRole("button", { name: "显示未启用的 Agent（1）" })).toBeVisible();
    });
    expect(screen.getByRole("checkbox", { name: "OpenCode" })).toBeChecked();
    expect(screen.getByText("未启用")).toBeVisible();
  });

  it("marks all supported agents as synced in mcp mode", async () => {
    vi.spyOn(api.providers, "listTenant").mockResolvedValue({ items: TENANT_PROVIDERS });

    renderWithQueryClient(
      <AgentPicker
        tenant="acme"
        capability="mcp"
        idPrefix="mcp-agent"
        value={[]}
        onChange={vi.fn()}
      />,
    );

    await waitFor(() => {
      expect(screen.queryByRole("checkbox", { name: "OpenCode" })).not.toBeInTheDocument();
    });
    expect(screen.queryByText("暂未同步")).not.toBeInTheDocument();
  });

  it("badges unsupported agents (Codex, Pi) and displays subagent sync note in subagent mode", async () => {
    vi.spyOn(api.providers, "listTenant").mockResolvedValue({ items: TENANT_PROVIDERS });

    renderWithQueryClient(
      <AgentPicker
        tenant="acme"
        capability="subagent"
        idPrefix="subagent-agent"
        value={[]}
        onChange={vi.fn()}
      />,
    );

    await waitFor(() => {
      expect(screen.queryByRole("checkbox", { name: "OpenCode" })).not.toBeInTheDocument();
    });

    expect(screen.getAllByText("暂不支持子代理")).toHaveLength(1);
    expect(
      screen.getByText(
        /托管子代理文件自动同步支持 Claude Code、Codex（\.toml）、Cursor、OpenCode、Antigravity 与 Qwen Code/,
      ),
    ).toBeVisible();
  });

  it("falls back to full AGENT_KINDS without calling tenantProviders when user lacks agents.view", () => {
    vi.mocked(access.useCan).mockReturnValue(false);
    const listSpy = vi.spyOn(api.providers, "listTenant");

    renderWithQueryClient(
      <AgentPicker
        tenant="acme"
        capability="skill"
        idPrefix="skill-agent"
        value={[]}
        onChange={vi.fn()}
      />,
    );

    expect(listSpy).not.toHaveBeenCalled();
    expect(screen.getAllByRole("checkbox")).toHaveLength(AGENT_KINDS.length);
  });

  it("submits newly supported agents from SkillDialog", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.providers, "listTenant").mockResolvedValue({ items: TENANT_PROVIDERS });
    const createSpy = vi.spyOn(api.skills, "create").mockResolvedValue({
      id: "skl_1",
      scope: "tenant",
      name: "ego-browser",
      description: "",
      applicable_agents: ["pi", "antigravity", "qwen-code"] as AgentKind[],
      status: "active",
      mode: "default",
      current_version: 0,
      created_by: "usr_1",
      created_at: "2026-12-09T00:00:00Z",
      updated_at: "2026-12-09T00:00:00Z",
    });

    renderWithQueryClient(<SkillDialog tenant="acme" initial={null} onClose={vi.fn()} />);

    await user.click(screen.getByRole("tab", { name: "手动新建" }));
    await waitFor(() => {
      expect(screen.queryByRole("checkbox", { name: "OpenCode" })).not.toBeInTheDocument();
    });
    await user.type(screen.getByLabelText("名称"), "ego-browser");
    await user.click(screen.getByRole("checkbox", { name: "Pi" }));
    await user.click(screen.getByRole("checkbox", { name: "Antigravity" }));
    await user.click(screen.getByRole("checkbox", { name: "Qwen Code" }));
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(createSpy).toHaveBeenCalledTimes(1));
    expect(createSpy.mock.calls[0]?.[0]?.body).toMatchObject({
      name: "ego-browser",
      applicable_agents: ["pi", "antigravity", "qwen-code"],
    });
  });

  it("keeps all supported Agent CLI options selectable when tenant provider policy returns a partial subset or omits agent_key", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.providers, "listTenant").mockResolvedValue({
      items: [
        makeProvider({
          driver: "claudeAgent",
          display_name: "Claude Code",
          category: "gateway",
          enabled: true,
        }),
        makeProvider({
          driver: "acpRegistry",
          acp_key: "qwen-code",
          display_name: "Qwen Code",
          category: "acp",
          enabled: true,
        }),
      ],
    });
    const onChange = vi.fn();

    renderWithQueryClient(
      <AgentPicker
        tenant="acme"
        capability="skill"
        idPrefix="subset-agent"
        value={[]}
        onChange={onChange}
      />,
    );

    const expandDisabled = await screen.findByRole("button", {
      name: "显示未启用的 Agent（5）",
    });
    expect(screen.getByRole("checkbox", { name: "Claude Code" })).toBeVisible();
    expect(screen.getByRole("checkbox", { name: "Qwen Code" })).toBeVisible();

    await user.click(expandDisabled);
    for (const label of ["Codex", "OpenCode", "Pi", "Antigravity", "Cursor"]) {
      expect(screen.getByRole("checkbox", { name: label })).toBeVisible();
    }

    await user.click(screen.getByRole("checkbox", { name: "Cursor" }));
    expect(onChange).toHaveBeenCalledWith(["cursor"]);
  });
});
