import type { components } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import * as access from "~/features/access/useCan";
import { McpTable } from "~/features/capabilities/components/CapabilityTables";
import { McpDialog } from "~/features/capabilities/components/McpDialog";
import { McpProxyAuditSheet } from "~/features/capabilities/components/McpProxyAuditSheet";
import { fillInput, renderWithQueryClient } from "~/test/render";

type Mcp = components["schemas"]["McpServer"];
type ProxyReq = components["schemas"]["McpProxyRequest"];

vi.mock("~/features/access/useCan", () => ({
  useCan: vi.fn(() => true),
}));

afterEach(() => {
  vi.restoreAllMocks();
  vi.mocked(access.useCan).mockReset().mockReturnValue(true);
});

const GATEWAY_MCP: Mcp = {
  id: "mcp_gw1",
  scope: "tenant",
  name: "linear",
  description: "Linear workspace",
  kind: "remote",
  remote: {
    url: "https://mcp.linear.app/mcp",
    transport: "streamable_http",
    headers: [{ name: "Authorization", secret_id: "sec_1", prefix: "Bearer " }],
  },
  delivery_mode: "gateway",
  applicable_agents: [],
  status: "active",
  mode: "default",
  config_version: 1,
  uncovered_domains: [],
  created_by: "usr_1",
  created_at: "2026-12-06T00:00:00Z",
  updated_at: "2026-12-06T00:00:00Z",
};

const DIRECT_MCP: Mcp = {
  id: "mcp_dir1",
  scope: "tenant",
  name: "jira",
  description: "Direct Jira MCP",
  kind: "remote",
  remote: {
    url: "https://mcp.jira.test/mcp",
    transport: "streamable_http",
    headers: [{ name: "Authorization", secret_id: "sec_1", prefix: "Bearer " }],
  },
  delivery_mode: "direct",
  applicable_agents: [],
  status: "active",
  mode: "default",
  config_version: 1,
  uncovered_domains: ["mcp.jira.test"],
  created_by: "usr_1",
  created_at: "2026-12-06T00:00:00Z",
  updated_at: "2026-12-06T00:00:00Z",
};

const STDIO_MCP: Mcp = {
  id: "mcp_stdio1",
  scope: "tenant",
  name: "local-fs",
  description: "Local filesystem",
  kind: "stdio",
  stdio: { command: "npx", args: ["-y", "@acme/fs"] },
  applicable_agents: [],
  status: "active",
  mode: "default",
  config_version: 1,
  created_by: "usr_1",
  created_at: "2026-12-06T00:00:00Z",
  updated_at: "2026-12-06T00:00:00Z",
};

describe("Phase 3 Remote MCP Gateway Proxy UI", () => {
  it("submits delivery_mode=gateway via dedicated /mcp-proxy/servers endpoint in McpDialog", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const createGatewaySpy = vi
      .spyOn(api.mcpServers, "createGateway")
      .mockResolvedValue(GATEWAY_MCP);
    const createLegacySpy = vi.spyOn(api.mcpServers, "create").mockResolvedValue(GATEWAY_MCP);
    const onClose = vi.fn();

    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={onClose} />);
    await fillInput(
      user,
      await screen.findByLabelText(/名称|Name/, {}, { timeout: 5000 }),
      "linear",
    );
    await user.click(screen.getByRole("button", { name: /远程|Remote/ }));
    await fillInput(
      user,
      await screen.findByLabelText(/地址|URL/, {}, { timeout: 5000 }),
      "https://mcp.linear.app/mcp",
    );
    await user.click(screen.getByRole("button", { name: /平台网关代理|Platform gateway proxy/ }));
    await user.click(screen.getByRole("button", { name: /保存|Save/ }));

    await waitFor(() => expect(createGatewaySpy).toHaveBeenCalledTimes(1));
    expect(createLegacySpy).not.toHaveBeenCalled();
    expect(createGatewaySpy.mock.calls[0]?.[0]).toMatchObject({
      body: {
        name: "linear",
        remote: {
          url: "https://mcp.linear.app/mcp",
          transport: "streamable_http",
        },
      },
    });
  });

  it("omits remote on description-only edit to avoid downgrading concurrent gateway switch", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const directMcp: Mcp = {
      ...GATEWAY_MCP,
      id: "mcp_dir1",
      name: "jira",
      description: "Old desc",
      remote: {
        url: "https://mcp.jira.test/mcp",
        transport: "streamable_http",
        headers: [],
      },
      delivery_mode: "direct",
    };
    const updateSpy = vi.spyOn(api.mcpServers, "update").mockResolvedValue(directMcp);
    const updateGatewaySpy = vi
      .spyOn(api.mcpServers, "updateGateway")
      .mockResolvedValue(GATEWAY_MCP);

    renderWithQueryClient(<McpDialog tenant="acme" initial={directMcp} onClose={vi.fn()} />);
    const descInput = await screen.findByLabelText(/说明|描述|Description/);
    await user.clear(descInput);
    await fillInput(user, descInput, "Updated desc");
    await user.click(screen.getByRole("button", { name: /保存|Save/ }));
    await waitFor(() => expect(updateSpy).toHaveBeenCalledTimes(1));
    expect(updateGatewaySpy).not.toHaveBeenCalled();
    expect(updateSpy.mock.calls[0]?.[0]?.body).toEqual({
      description: "Updated desc",
    });
    expect("remote" in (updateSpy.mock.calls[0]?.[0]?.body ?? {})).toBe(false);
    expect("applicable_agents" in (updateSpy.mock.calls[0]?.[0]?.body ?? {})).toBe(false);
  });

  it("omits delivery_mode and uses updateConfig (not updateGateway) when editing URL on a gateway MCP without toggling mode", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const updateSpy = vi.spyOn(api.mcpServers, "update").mockResolvedValue(GATEWAY_MCP);
    const updateConfigSpy = vi.spyOn(api.mcpServers, "updateConfig").mockResolvedValue(GATEWAY_MCP);
    const updateGatewaySpy = vi
      .spyOn(api.mcpServers, "updateGateway")
      .mockResolvedValue(GATEWAY_MCP);

    renderWithQueryClient(<McpDialog tenant="acme" initial={GATEWAY_MCP} onClose={vi.fn()} />);
    await waitFor(() => expect(screen.getByLabelText(/说明|描述|Description/)).toHaveFocus());
    const urlInput = screen.getByLabelText(/地址|URL/);
    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://mcp.linear.app/v2");
    await user.click(screen.getByRole("button", { name: /保存|Save/ }));
    await waitFor(() => expect(updateConfigSpy).toHaveBeenCalledTimes(1));
    expect(updateSpy).not.toHaveBeenCalled();
    expect(updateGatewaySpy).not.toHaveBeenCalled();
    const body = updateConfigSpy.mock.calls[0]?.[0]?.body as {
      remote?: Record<string, unknown>;
      delivery_mode?: string;
      expected_config_version?: number;
    };
    expect(body.expected_config_version).toBe(GATEWAY_MCP.config_version);
    expect(body.remote).toMatchObject({
      url: "https://mcp.linear.app/v2",
      transport: "streamable_http",
    });
    expect("delivery_mode" in body).toBe(false);
    expect("delivery_mode" in (body.remote ?? {})).toBe(false);
  });

  it("uses updateGateway only when actively switching a direct MCP to gateway", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const directMcp: Mcp = {
      ...GATEWAY_MCP,
      id: "mcp_dir_toggle",
      name: "jira",
      config_version: 3,
      remote: {
        url: "https://mcp.jira.test/mcp",
        transport: "streamable_http",
        headers: [],
      },
      delivery_mode: "direct",
    };
    const updateSpy = vi.spyOn(api.mcpServers, "update").mockResolvedValue(directMcp);
    const updateGatewaySpy = vi
      .spyOn(api.mcpServers, "updateGateway")
      .mockResolvedValue(GATEWAY_MCP);

    renderWithQueryClient(<McpDialog tenant="acme" initial={directMcp} onClose={vi.fn()} />);
    await waitFor(() => expect(screen.getByLabelText(/说明|描述|Description/)).toHaveFocus());
    await user.click(screen.getByRole("button", { name: /平台网关代理|Platform gateway proxy/ }));
    await user.click(screen.getByRole("button", { name: /保存|Save/ }));
    await waitFor(() => expect(updateGatewaySpy).toHaveBeenCalledTimes(1));
    expect(updateSpy).not.toHaveBeenCalled();
    expect(updateGatewaySpy.mock.calls[0]?.[0]?.body).toEqual({
      remote: {
        url: "https://mcp.jira.test/mcp",
        transport: "streamable_http",
        headers: [],
      },
      expected_config_version: 3,
    });
  });

  it("omits stdio on description-only edit when stdio args contain empty strings or spaces", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const weirdStdio: Mcp = {
      ...STDIO_MCP,
      id: "mcp_stdio_ws",
      stdio: { command: "npx", args: ["", "  keep  "] },
    };
    const updateSpy = vi.spyOn(api.mcpServers, "update").mockResolvedValue(weirdStdio);

    renderWithQueryClient(<McpDialog tenant="acme" initial={weirdStdio} onClose={vi.fn()} />);
    const descInput = await screen.findByLabelText(/说明|描述|Description/);
    await user.clear(descInput);
    await fillInput(user, descInput, "Only description changed");
    await user.click(screen.getByRole("button", { name: /保存|Save/ }));
    await waitFor(() => expect(updateSpy).toHaveBeenCalledTimes(1));
    expect(updateSpy.mock.calls[0]?.[0]?.body).toEqual({
      description: "Only description changed",
    });
    expect("stdio" in (updateSpy.mock.calls[0]?.[0]?.body ?? {})).toBe(false);
  });

  it("preserves untouched stdio args containing empty strings or spaces when editing command", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const weirdStdio: Mcp = {
      ...STDIO_MCP,
      id: "mcp_stdio_ws2",
      stdio: { command: "npx", args: ["", "  keep  "] },
    };
    const updateConfigSpy = vi.spyOn(api.mcpServers, "updateConfig").mockResolvedValue(weirdStdio);

    renderWithQueryClient(<McpDialog tenant="acme" initial={weirdStdio} onClose={vi.fn()} />);
    await waitFor(() => expect(screen.getByLabelText(/说明|描述|Description/)).toHaveFocus());
    const cmdInput = screen.getByLabelText(/命令|Command/);
    await user.clear(cmdInput);
    await fillInput(user, cmdInput, "uvx");
    await user.click(screen.getByRole("button", { name: /保存|Save/ }));
    await waitFor(() => expect(updateConfigSpy).toHaveBeenCalledTimes(1));
    expect(updateConfigSpy.mock.calls[0]?.[0]?.body).toEqual({
      expected_config_version: weirdStdio.config_version,
      stdio: {
        command: "uvx",
        args: ["", "  keep  "],
        env: [],
        install: undefined,
      },
    });
  });

  it("preserves sibling empty strings and whitespace when editing one stdio argument line", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const weirdStdio: Mcp = {
      ...STDIO_MCP,
      id: "mcp_stdio_ws3",
      config_version: 4,
      stdio: { command: "npx", args: ["", "  keep  ", "old"] },
    };
    const updateConfigSpy = vi.spyOn(api.mcpServers, "updateConfig").mockResolvedValue(weirdStdio);

    renderWithQueryClient(<McpDialog tenant="acme" initial={weirdStdio} onClose={vi.fn()} />);
    await waitFor(() => expect(screen.getByLabelText(/说明|描述|Description/)).toHaveFocus());
    const argsInput = screen.getByLabelText(/参数|Arguments/);
    await user.clear(argsInput);
    await user.type(argsInput, "{enter}  keep  {enter}new");
    await user.click(screen.getByRole("button", { name: /保存|Save/ }));
    await waitFor(() => expect(updateConfigSpy).toHaveBeenCalledTimes(1));
    expect(updateConfigSpy.mock.calls[0]?.[0]?.body).toEqual({
      expected_config_version: 4,
      stdio: {
        command: "npx",
        args: ["", "  keep  ", "new"],
        env: [],
        install: undefined,
      },
    });
  });

  it("omits unchanged delivery_mode on remote URL edit and rejects URL fragments", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const directMcp: Mcp = {
      ...GATEWAY_MCP,
      id: "mcp_dir1",
      name: "jira",
      description: "Old desc",
      remote: {
        url: "https://mcp.jira.test/mcp",
        transport: "streamable_http",
        headers: [],
      },
      delivery_mode: "direct",
    };
    const updateConfigSpy = vi.spyOn(api.mcpServers, "updateConfig").mockResolvedValue(directMcp);

    renderWithQueryClient(<McpDialog tenant="acme" initial={directMcp} onClose={vi.fn()} />);
    await waitFor(() => expect(screen.getByLabelText(/说明|描述|Description/)).toHaveFocus());
    const urlInput = screen.getByLabelText(/地址|URL/);
    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://mcp.jira.test/v2#frag");
    expect(screen.getByRole("button", { name: /保存|Save/ })).toBeDisabled();
    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://mcp.jira.test/v2");
    expect(urlInput).toHaveValue("https://mcp.jira.test/v2");
    const saveBtn = screen.getByRole("button", { name: /保存|Save/ });
    expect(saveBtn).toBeEnabled();
    await user.click(saveBtn);
    await waitFor(() => expect(updateConfigSpy).toHaveBeenCalledTimes(1));
    const body = updateConfigSpy.mock.calls[0]?.[0]?.body as {
      remote?: Record<string, unknown>;
      delivery_mode?: string;
    };
    expect(body?.remote).toMatchObject({
      url: "https://mcp.jira.test/v2",
      transport: "streamable_http",
    });
    expect("delivery_mode" in (body ?? {})).toBe(false);
    expect("delivery_mode" in (body?.remote ?? {})).toBe(false);
  });

  it("sends explicit delivery_mode=direct when administrator actively switches gateway back to direct", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const updateConfigSpy = vi.spyOn(api.mcpServers, "updateConfig").mockResolvedValue(GATEWAY_MCP);

    renderWithQueryClient(<McpDialog tenant="acme" initial={GATEWAY_MCP} onClose={vi.fn()} />);
    await user.click(await screen.findByRole("button", { name: /直连|Direct/ }));
    await user.click(screen.getByRole("button", { name: /保存|Save/ }));
    await waitFor(() => expect(updateConfigSpy).toHaveBeenCalledTimes(1));
    expect(updateConfigSpy.mock.calls[0]?.[0]?.body).toMatchObject({
      expected_config_version: GATEWAY_MCP.config_version,
      delivery_mode: "direct",
      remote: {
        url: "https://mcp.linear.app/mcp",
      },
    });
  });

  it("shows gateway + stdio badges, tests connectivity, and handles test failures cleanly", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [GATEWAY_MCP, STDIO_MCP] });
    const testSpy = vi
      .spyOn(api.mcpServers, "test")
      .mockResolvedValueOnce({
        ok: true,
        transport: "streamable_http",
        status_code: 200,
        latency_ms: 53,
        checked_at: "2026-12-06T01:00:00Z",
      })
      .mockResolvedValueOnce({
        ok: false,
        error_class: "auth",
        transport: "streamable_http",
        status_code: 401,
        latency_ms: 21,
        checked_at: "2026-12-06T01:00:05Z",
      });
    const toastSpy = vi.spyOn(toast, "add");

    renderWithQueryClient(<McpTable tenant="acme" />);
    await screen.findByText("linear");
    expect(screen.getByText("local-fs")).toBeInTheDocument();
    expect(screen.getByText(/平台网关代理|Platform gateway proxy/)).toBeInTheDocument();
    expect(screen.getByText(/本地（stdio）|Local \(stdio\)/)).toBeInTheDocument();
    expect(screen.getByText(/实例内运行|In-instance/)).toBeInTheDocument();

    const row = screen.getByRole("row", { name: /linear/ });
    const actionsBtn = within(row).getByRole("button", {
      name: /linear 的操作|Actions for linear/,
    });
    await user.click(actionsBtn);
    await screen.findByRole("menuitem", { name: /测试连通性|Test connection/ });
    expect(screen.queryByRole("menuitem", { name: /远程域名|Remote domains/ })).toBeNull();
    await user.click(screen.getByRole("menuitem", { name: /测试连通性|Test connection/ }));
    await waitFor(() => expect(testSpy).toHaveBeenCalledTimes(1));
    expect(toastSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "success",
        title: expect.stringMatching(/平台网关可以访问 linear|platform gateway can reach linear/),
        description: undefined,
      }),
    );

    const refreshedBtn = within(screen.getByRole("row", { name: /linear/ })).getByRole("button", {
      name: /linear 的操作|Actions for linear/,
    });
    await waitFor(() => expect(refreshedBtn).toHaveAttribute("aria-expanded", "false"));
    await user.click(refreshedBtn);
    await user.click(await screen.findByRole("menuitem", { name: /测试连通性|Test connection/ }));
    await waitFor(() => expect(testSpy).toHaveBeenCalledTimes(2));
    expect(toastSpy).toHaveBeenCalledWith(expect.objectContaining({ type: "error" }));
  });

  it("clarifies that direct MCP connectivity probes originate from Gateway and notes egress policy", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [DIRECT_MCP] });
    const testSpy = vi.spyOn(api.mcpServers, "test").mockResolvedValueOnce({
      ok: true,
      transport: "streamable_http",
      status_code: 200,
      latency_ms: 31,
      checked_at: "2026-12-06T01:00:00Z",
    });
    const toastSpy = vi.spyOn(toast, "add");

    renderWithQueryClient(<McpTable tenant="acme" />);
    await screen.findByText("jira");
    const row = screen.getByRole("row", { name: /jira/ });
    await user.click(within(row).getByRole("button", { name: /jira 的操作|Actions for jira/ }));
    expect(screen.queryByRole("menuitem", { name: /请求记录|Request log/ })).toBeNull();
    await user.click(await screen.findByRole("menuitem", { name: /测试连通性|Test connection/ }));
    await waitFor(() => expect(testSpy).toHaveBeenCalledTimes(1));
    expect(toastSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "success",
        title: expect.stringMatching(/平台网关可以访问 jira|platform gateway can reach jira/),
        description: expect.stringMatching(/出站规则|egress rules/),
      }),
    );
  });

  it("renders metadata-only audit rows, supports retry on error, and paginates", async () => {
    const user = userEvent.setup();
    const row1: ProxyReq = {
      id: "mrq_1",
      project_id: "prj_1",
      user_id: "usr_1",
      instance_id: "ins_alpha",
      mcp_server_id: "mcp_gw1",
      mcp_server_name: "linear",
      transport: "streamable_http",
      method: "POST",
      status: "ok",
      status_code: 200,
      latency_ms: 77,
      bytes_in: 128,
      bytes_out: 512,
      occurred_at: "2026-12-06T01:00:00Z",
    };
    const row2: ProxyReq = {
      ...row1,
      id: "mrq_2",
      instance_id: "ins_beta",
      status: "denied",
      error_class: "denied",
      status_code: 403,
      latency_ms: 5,
    };
    const listSpy = vi
      .spyOn(api.mcpServers, "listRequests")
      .mockRejectedValueOnce(new Error("transient"))
      .mockResolvedValueOnce({ items: [row1], next_page_token: "tok_2" })
      .mockResolvedValueOnce({ items: [row2] });

    renderWithQueryClient(<McpProxyAuditSheet tenant="acme" mcp={GATEWAY_MCP} onClose={vi.fn()} />);

    await user.click(await screen.findByRole("button", { name: /重试|Retry/ }));
    await screen.findByText("ins_alpha");
    expect(screen.getByText("77 ms")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /下一页|Next/ }));
    await screen.findByText("ins_beta");
    expect(listSpy).toHaveBeenLastCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { mcp_server: "mcp_gw1" },
      query: { status: undefined, page_token: "tok_2", page_size: 50 },
      signal: expect.any(AbortSignal),
    });
  });

  it("keeps Previous pagination control visible when a cursor page becomes empty in McpProxyAuditSheet", async () => {
    const user = userEvent.setup();
    const row1: ProxyReq = {
      id: "mrq_1",
      project_id: "prj_1",
      user_id: "usr_1",
      instance_id: "ins_page1",
      mcp_server_id: "mcp_gw1",
      mcp_server_name: "linear",
      transport: "streamable_http",
      method: "POST",
      status: "ok",
      status_code: 200,
      latency_ms: 12,
      bytes_in: 10,
      bytes_out: 20,
      occurred_at: "2026-12-06T01:00:00Z",
    };
    vi.spyOn(api.mcpServers, "listRequests")
      .mockResolvedValueOnce({ items: [row1], next_page_token: "tok_empty_page2" })
      .mockResolvedValueOnce({ items: [] })
      .mockResolvedValueOnce({ items: [row1], next_page_token: "tok_empty_page2" });

    renderWithQueryClient(<McpProxyAuditSheet tenant="acme" mcp={GATEWAY_MCP} onClose={vi.fn()} />);
    await screen.findByText("ins_page1");
    await user.click(screen.getByRole("button", { name: /下一页|Next/ }));
    await screen.findByText(
      /还没有经平台网关代理的请求|No requests through the platform gateway proxy/,
    );
    const prevBtn = screen.getByRole("button", { name: /上一页|Previous/ });
    expect(prevBtn).toBeEnabled();
    await user.click(prevBtn);
    await screen.findByText("ins_page1");
  });

  it("hides audit and test menu items from project members on project-scoped MCPs", async () => {
    const user = userEvent.setup();
    const projectMcp: Mcp = {
      ...GATEWAY_MCP,
      id: "mcp_prj1",
      scope: "project",
      project_id: "prj_1",
      name: "project-linear",
    };
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [projectMcp] });
    vi.mocked(access.useCan).mockReturnValue(false);

    renderWithQueryClient(<McpTable tenant="acme" projectId="prj_1" />);
    await screen.findByText("project-linear");
    await user.click(
      within(screen.getByRole("row", { name: /project-linear/ })).getByRole("button", {
        name: /project-linear 的操作|Actions for project-linear/,
      }),
    );
    await screen.findByRole("menuitem", { name: /编辑|Edit/ });
    expect(screen.queryByRole("menuitem", { name: /请求记录|Request log/ })).toBeNull();
    expect(screen.queryByRole("menuitem", { name: /测试连通性|Test connection/ })).toBeNull();
  });

  it("shows audit and test menu items to project admins on their managed project MCPs", async () => {
    const user = userEvent.setup();
    const projectMcp: Mcp = {
      ...GATEWAY_MCP,
      id: "mcp_prj1",
      scope: "project",
      project_id: "prj_1",
      name: "project-linear",
    };
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [projectMcp] });
    vi.mocked(access.useCan).mockImplementation(
      (action, res) => action === "project.manage" && res?.projectId === "prj_1",
    );

    renderWithQueryClient(<McpTable tenant="acme" projectId="prj_1" />);
    await screen.findByText("project-linear");
    await user.click(
      within(screen.getByRole("row", { name: /project-linear/ })).getByRole("button", {
        name: /project-linear 的操作|Actions for project-linear/,
      }),
    );
    expect(
      await screen.findByRole("menuitem", { name: /请求记录|Request log/ }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("menuitem", { name: /测试连通性|Test connection/ }),
    ).toBeInTheDocument();
  });

  it("emits canonical web_search URL in JSON view after switching from standard mode with a filled URL", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });

    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={vi.fn()} />);
    await fillInput(user, await screen.findByLabelText(/名称|Name/), "search-mcp");
    await user.click(screen.getByRole("button", { name: /远程|Remote/ }));
    await fillInput(user, screen.getByLabelText(/地址|URL/), "https://stale.example.com/mcp");
    await user.click(screen.getByRole("button", { name: /内置联网搜索|Web search/ }));
    await user.click(screen.getByRole("button", { name: "JSON" }));

    const editor = (await screen.findByLabelText(
      /MCP 配置 JSON|MCP config JSON/,
    )) as HTMLTextAreaElement;
    expect(JSON.parse(editor.value)).toMatchObject({
      mcpServers: {
        "search-mcp": {
          url: "https://api.tavily.com/search",
        },
      },
    });
  });
});
