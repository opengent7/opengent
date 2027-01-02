import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import * as access from "~/features/access/useCan";
import { McpDialog } from "~/features/capabilities/components/McpDialog";
import {
  isMcpDraftDirty,
  type McpDraftSnapshot,
} from "~/features/capabilities/components/McpDialogBody";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

const renderCounts = vi.hoisted(() => ({ stdioFields: 0 }));

vi.mock("~/features/capabilities/components/McpStdioFields", async (importOriginal) => {
  const actual =
    await importOriginal<typeof import("~/features/capabilities/components/McpStdioFields")>();
  return {
    ...actual,
    McpStdioFields: (props: Parameters<typeof actual.McpStdioFields>[0]) => {
      renderCounts.stdioFields += 1;
      return actual.McpStdioFields(props);
    },
  };
});

vi.mock("~/features/access/useCan", () => ({
  useCan: vi.fn(() => false),
}));

afterEach(() => {
  vi.restoreAllMocks();
  vi.mocked(access.useCan).mockReset().mockReturnValue(false);
});

describe("McpDialog unsaved draft guard", () => {
  it("warns about T3 delivery without narrowing the platform name contract", async () => {
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={vi.fn()} />);
    const field = await screen.findByLabelText("名称");
    fireEvent.click(screen.getByRole("button", { name: "远程" }));
    fireEvent.change(await screen.findByLabelText("地址"), {
      target: { value: "https://example.com/mcp" },
    });
    const save = screen.getByRole("button", { name: "保存" });
    for (const value of ["1docs", "t3-code", "t3-code-direct", "a".repeat(49), "a".repeat(64)]) {
      fireEvent.change(field, { target: { value } });
      expect(screen.getByText(/T3.*48.*t3-code-direct/)).toBeVisible();
      expect(save).toBeEnabled();
    }
    fireEvent.change(field, { target: { value: "a".repeat(65) } });
    expect(save).toBeDisabled();
    fireEvent.change(field, { target: { value: "a".repeat(48) } });
    expect(screen.queryByText(/T3.*48.*t3-code-direct/)).toBeNull();
    expect(save).toBeEnabled();
    fireEvent.click(screen.getByRole("button", { name: "JSON" }));
    fireEvent.change(screen.getByLabelText("MCP 配置 JSON"), {
      target: { value: JSON.stringify({ mcpServers: { "t3-code": { command: "test" } } }) },
    });
    expect(screen.getByText(/T3.*48.*t3-code-direct/)).toBeVisible();
  });

  it("closes an untouched dialog right away", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const onClose = vi.fn();
    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={onClose} />);
    await user.click(await screen.findByRole("button", { name: "取消" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("asks before discarding a typed server and only closes after confirming", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const onClose = vi.fn();
    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={onClose} />);
    await fillInput(user, await screen.findByLabelText("名称"), "linear");
    await user.keyboard("{Escape}");
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "取消" }).at(-1)!);
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByLabelText("名称")).toHaveValue("linear");

    await user.click(screen.getByRole("button", { name: "取消" }));
    await user.click(await screen.findByRole("button", { name: "放弃修改" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });

  it("still allows canceling and discarding after a 409 conflict error on save", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.mcpServers, "createGateway").mockRejectedValue(
      new ApiError(409, "CONFLICT", "conflict", {}, "req_409"),
    );
    const onClose = vi.fn();

    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={onClose} />);
    await fillInput(user, await screen.findByLabelText("名称"), "qa-mcp");
    await user.click(screen.getByRole("button", { name: "远程" }));
    await fillInput(user, screen.getByLabelText("地址"), "https://example.com/mcp");
    await user.click(screen.getByRole("button", { name: "保存" }));

    expect(await screen.findByText(/req_409/)).toBeVisible();

    await user.click(screen.getByRole("button", { name: "关闭" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "放弃修改" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });
});

describe("McpDialog Magpie parity features", () => {
  it("supports single-line stdio command and one-click pinned package install detection", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const createSpy = vi.spyOn(api.mcpServers, "create").mockResolvedValue({
      id: "mcp_1",
      scope: "tenant",
      name: "fs",
      description: "",
      kind: "stdio",
      stdio: {
        command: "npx",
        args: ["-y", "@acme/fs@1.2.3"],
        install: { type: "npm", package: "@acme/fs", version: "1.2.3" },
      },
      applicable_agents: [],
      status: "active",
      mode: "default",
      config_version: 1,
      created_by: "usr_1",
      created_at: "",
      updated_at: "",
    });

    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={vi.fn()} />);
    await fillInput(user, await screen.findByLabelText("名称"), "fs");
    await fillInput(user, screen.getByLabelText("命令"), "npx -y @acme/fs@1.2.3");

    const chip = await screen.findByRole("button", { name: /命令中包含固定版本的包/ });
    await user.click(chip);
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(createSpy).toHaveBeenCalledTimes(1));
    expect(createSpy.mock.calls[0]?.[0]?.body).toMatchObject({
      name: "fs",
      kind: "stdio",
      stdio: {
        command: "npx",
        args: ["-y", "@acme/fs@1.2.3"],
        install: { type: "npm", package: "@acme/fs", version: "1.2.3" },
      },
    });
  });

  it("fills the form on pasting a single-server .mcp.json and blocks plaintext Authorization until saved as secret", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const createSecretSpy = vi.spyOn(api.secrets, "create").mockResolvedValue({
      id: "sec_new",
      scope: "tenant",
      name: "linear-authorization",
      type: "env",
      env_name: "LINEAR_AUTHORIZATION",
      file_name: "",
      description: "",
      allowed_project_ids: [],
      last4: "cret",
      created_by: "usr_1",
      created_at: "",
      updated_at: "",
    });
    const createGwSpy = vi.spyOn(api.mcpServers, "createGateway").mockResolvedValue({
      id: "mcp_gw",
      scope: "tenant",
      name: "linear",
      description: "",
      kind: "remote",
      delivery_mode: "gateway",
      remote: {
        url: "https://mcp.linear.app/mcp",
        transport: "streamable_http",
        headers: [{ name: "Authorization", secret_id: "sec_new", prefix: "Bearer " }],
      },
      applicable_agents: [],
      status: "active",
      mode: "default",
      config_version: 1,
      created_by: "usr_1",
      created_at: "",
      updated_at: "",
    });

    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={vi.fn()} />);

    const snippet = JSON.stringify({
      mcpServers: {
        linear: {
          url: "https://mcp.linear.app/mcp",
          headers: { Authorization: "Bearer super_secret" },
        },
      },
    });
    fireEvent.paste(await screen.findByLabelText("名称"), {
      clipboardData: { getData: () => snippet },
    });

    await waitFor(() => expect(screen.getByLabelText("名称")).toHaveValue("linear"));
    expect(screen.getByLabelText("地址")).toHaveValue("https://mcp.linear.app/mcp");
    expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();

    await user.click(screen.getByRole("button", { name: "存为新密钥" }));
    await user.click(screen.getByRole("button", { name: "创建并绑定" }));

    await waitFor(() => expect(createSecretSpy).toHaveBeenCalledTimes(1));
    expect(createSecretSpy.mock.calls[0]?.[0]?.body).toMatchObject({
      type: "env",
      name: "linear-authorization",
      env_name: "LINEAR_AUTHORIZATION",
      value: "super_secret",
    });

    await waitFor(() => expect(screen.getByRole("button", { name: "保存" })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(createGwSpy).toHaveBeenCalledTimes(1));
    expect(createGwSpy.mock.calls[0]?.[0]?.body).toMatchObject({
      name: "linear",
      remote: {
        url: "https://mcp.linear.app/mcp",
        headers: [{ name: "Authorization", secret_id: "sec_new", prefix: "Bearer " }],
      },
    });
  });

  it("opens batch import dialog when pasting multi-server .mcp.json", async () => {
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [] });

    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={vi.fn()} />);

    const multi = JSON.stringify({
      mcpServers: {
        alpha: { command: "npx", args: ["-y", "@acme/alpha"] },
        beta: { url: "https://mcp.beta.dev/mcp" },
      },
    });
    fireEvent.paste(await screen.findByLabelText("名称"), {
      clipboardData: { getData: () => multi },
    });

    expect(await screen.findByText("批量导入 2 个 MCP Server")).toBeVisible();
    expect(screen.getByRole("checkbox", { name: "alpha" })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "beta" })).toBeChecked();
  });

  it("toggles between Form and JSON view with live round-trip", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });

    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={vi.fn()} />);
    await fillInput(user, await screen.findByLabelText("名称"), "demo");
    await fillInput(user, screen.getByLabelText("命令"), "uvx mcp-demo");

    await user.click(screen.getByRole("button", { name: "JSON" }));
    const editor = await screen.findByLabelText("MCP 配置 JSON");
    expect((editor as HTMLTextAreaElement).value).toContain('"command": "uvx"');
    expect((editor as HTMLTextAreaElement).value).toContain('"mcp-demo"');

    fireEvent.change(editor, {
      target: {
        value: JSON.stringify({
          mcpServers: { demo: { url: "https://mcp.demo.dev/mcp" } },
        }),
      },
    });
    await user.click(screen.getByRole("button", { name: "表单" }));
    expect(await screen.findByLabelText("地址")).toHaveValue("https://mcp.demo.dev/mcp");
  });

  it("blocks untouched legacy plaintext Authorization header if remote URL changes origin", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });

    renderWithQueryClient(
      <McpDialog
        tenant="acme"
        initial={{
          id: "mcp_legacy",
          scope: "tenant",
          name: "legacy-remote",
          description: "Legacy",
          kind: "remote",
          delivery_mode: "direct",
          remote: {
            url: "https://api.example.com/v1",
            transport: "streamable_http",
            headers: [{ name: "Authorization", value: "Bearer legacy-tok" }],
          },
          applicable_agents: [],
          status: "active",
          mode: "default",
          config_version: 1,
          created_by: "usr_1",
          created_at: "",
          updated_at: "",
        }}
        onClose={vi.fn()}
      />,
    );

    expect(await screen.findByRole("button", { name: "保存" })).toBeEnabled();

    const urlInput = screen.getByLabelText("地址");
    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://other.example.net/v1");
    expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  });

  it("clears single-line command error when expanding to per-line args mode and preserves saveability", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });

    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={vi.fn()} />);
    await fillInput(user, await screen.findByLabelText("名称"), "shell-edge");
    await fillInput(user, screen.getByLabelText("命令"), "npx foo | cat");

    expect(screen.getByText(/不支持管道、重定向/)).toBeVisible();
    expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();

    await user.click(screen.getByRole("button", { name: "逐行编辑参数" }));
    const cmdInput = screen.getByLabelText("命令");
    await user.clear(cmdInput);
    await fillInput(user, cmdInput, "npx");
    expect(screen.getByRole("button", { name: "保存" })).toBeEnabled();
  });

  it("does not mark dialog dirty when merely viewing JSON tab without editing", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const onClose = vi.fn();

    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={onClose} />);
    await user.click(await screen.findByRole("button", { name: "JSON" }));
    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("respects stdio prefill kind, command, and args from Discover custom add", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const createSpy = vi.spyOn(api.mcpServers, "create").mockResolvedValue({
      id: "mcp_prefill",
      scope: "tenant",
      name: "my-demo-mcp",
      description: "",
      kind: "stdio",
      stdio: { command: "npx", args: ["-y", "@acme/my-demo-mcp"] },
      applicable_agents: [],
      status: "active",
      mode: "default",
      config_version: 1,
      created_by: "usr_1",
      created_at: "",
      updated_at: "",
    });
    const onClose = vi.fn();

    renderWithQueryClient(
      <McpDialog
        tenant="acme"
        initial={null}
        prefill={{
          name: "my-demo-mcp",
          kind: "stdio",
          command: "npx",
          args: ["-y", "@acme/my-demo-mcp"],
        }}
        onClose={onClose}
      />,
    );

    expect(await screen.findByLabelText("名称")).toHaveValue("my-demo-mcp");
    expect(screen.getByLabelText("命令")).toHaveValue("npx -y @acme/my-demo-mcp");
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(createSpy).toHaveBeenCalledTimes(1));
    expect(createSpy.mock.calls[0]?.[0]?.body).toMatchObject({
      name: "my-demo-mcp",
      kind: "stdio",
      stdio: { command: "npx", args: ["-y", "@acme/my-demo-mcp"] },
    });
  });

  it("respects remote prefill url and transport from Discover custom add", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const onClose = vi.fn();

    renderWithQueryClient(
      <McpDialog
        tenant="acme"
        initial={null}
        prefill={{
          name: "demo-remote",
          kind: "remote",
          url: "https://mcp.demo.example/sse",
          transport: "sse",
        }}
        onClose={onClose}
      />,
    );

    expect(await screen.findByLabelText("名称")).toHaveValue("demo-remote");
    expect(screen.getByLabelText("地址")).toHaveValue("https://mcp.demo.example/sse");
    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("blocks new plaintext credential env vars on stdio save, but allows unchanged legacy plaintext env on edit", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const createSpy = vi.spyOn(api.mcpServers, "create");

    const { unmount } = renderWithQueryClient(
      <McpDialog tenant="acme" initial={null} onClose={vi.fn()} />,
    );
    await fillInput(user, await screen.findByLabelText("名称"), "creds-stdio");
    await fillInput(user, screen.getByLabelText("命令"), "npx -y @acme/tool@1.0.0");
    const envGroup = screen.getByRole("group", { name: "环境变量" });
    await user.click(envGroup.querySelector("button")!);
    await fillInput(user, screen.getByLabelText("环境变量第 1 行的名称"), "GITHUB_TOKEN");
    await fillInput(user, screen.getByLabelText("环境变量第 1 行的值"), "ghp_1234567890abcdef");
    expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
    expect(createSpy).not.toHaveBeenCalled();
    unmount();

    const updateSpy = vi.spyOn(api.mcpServers, "update").mockResolvedValue({
      id: "mcp_legacy",
      scope: "tenant",
      name: "legacy-stdio-renamed",
      description: "",
      kind: "stdio",
      stdio: {
        command: "npx",
        args: ["-y", "@acme/tool@1.0.0"],
        env: [{ name: "GITHUB_TOKEN", value: "ghp_legacy_unchanged" }],
      },
      applicable_agents: [],
      status: "active",
      mode: "default",
      config_version: 2,
      created_by: "usr_1",
      created_at: "",
      updated_at: "",
    });

    renderWithQueryClient(
      <McpDialog
        tenant="acme"
        initial={{
          id: "mcp_legacy",
          scope: "tenant",
          name: "legacy-stdio",
          description: "",
          kind: "stdio",
          stdio: {
            command: "npx",
            args: ["-y", "@acme/tool@1.0.0"],
            env: [{ name: "GITHUB_TOKEN", value: "ghp_legacy_unchanged" }],
          },
          applicable_agents: [],
          status: "active",
          mode: "default",
          config_version: 1,
          created_by: "usr_1",
          created_at: "",
          updated_at: "",
        }}
        onClose={vi.fn()}
      />,
    );

    const descInput = await screen.findByLabelText("说明");
    await fillInput(user, descInput, "updated description");
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(updateSpy).toHaveBeenCalledTimes(1));
  });

  it("preserves unknown advanced JSON fields losslessly across JSON, Form, and back to JSON", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });

    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={vi.fn()} />);

    await user.click(await screen.findByRole("button", { name: "JSON" }));
    const editor = await screen.findByLabelText("MCP 配置 JSON");
    fireEvent.change(editor, {
      target: {
        value: JSON.stringify({
          mcpServers: {
            linear: {
              type: "http",
              url: "https://mcp.linear.app/mcp",
              timeout: 45000,
              alwaysAllow: ["list_issues"],
              customMeta: { team: "infra" },
            },
          },
        }),
      },
    });

    await user.click(screen.getByRole("button", { name: "表单" }));
    const urlInput = await screen.findByLabelText("地址");
    expect(urlInput).toHaveValue("https://mcp.linear.app/mcp");
    expect(screen.getByTestId("mcp-preserved-json-fields")).toHaveTextContent(
      "timeout, alwaysAllow, customMeta",
    );

    await user.clear(urlInput);
    await fillInput(user, urlInput, "https://mcp.linear.app/v2/mcp");

    await user.click(screen.getByRole("button", { name: "JSON" }));
    const editorAgain = (await screen.findByLabelText("MCP 配置 JSON")) as HTMLTextAreaElement;
    expect(JSON.parse(editorAgain.value)).toEqual({
      mcpServers: {
        linear: {
          type: "http",
          url: "https://mcp.linear.app/v2/mcp",
          timeout: 45000,
          alwaysAllow: ["list_issues"],
          customMeta: { team: "infra" },
        },
      },
    });
  });

  it("displays T3 ManagedPolicy lock guidance when editing a managed MCP or when managed-only mode is active", async () => {
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });

    const { unmount } = renderWithQueryClient(
      <McpDialog
        tenant="acme"
        initial={{
          id: "mcp_locked",
          scope: "tenant",
          name: "github",
          description: "",
          kind: "remote",
          delivery_mode: "gateway",
          remote: { url: "https://mcp.github.com/mcp", transport: "streamable_http", headers: [] },
          applicable_agents: [],
          status: "active",
          mode: "default",
          config_version: 1,
          created_by: "usr_1",
          created_at: "",
          updated_at: "",
        }}
        onClose={vi.fn()}
      />,
    );

    const lockedAlert = await screen.findByTestId("mcp-managed-policy-guidance");
    expect(lockedAlert).toHaveTextContent(i18n.t("capabilities:mcp.managedPolicy.lockedTitle"));
    unmount();

    vi.mocked(access.useCan).mockImplementation((action) => action === "settings.view");
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "ten_1",
      name: "Acme",
      slug: "acme",
      plan_id: "pln_default",
      status: "active",
      default_locale: "zh-CN",
      default_timezone: "UTC",
      security_policy: {
        min_sandbox_level: "standard",
        allow_member_capabilities: false,
      },
      quota_overrides: {},
      quotas: {},
      branding: {},
      created_at: "2026-10-01T00:00:00Z",
    } as never);

    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={vi.fn()} />);

    const managedOnlyAlert = await screen.findByTestId("mcp-managed-policy-guidance");
    expect(managedOnlyAlert).toHaveTextContent(
      i18n.t("capabilities:mcp.managedPolicy.managedOnlyTitle"),
    );
  });
});

describe("McpDialog thin-shell lazy split, structural dirty parity, and render isolation", () => {
  const BASE_DRAFT: McpDraftSnapshot = {
    name: "linear",
    description: "Initial desc",
    kind: "stdio",
    command: "npx",
    argsText: "-y\n@acme/linear",
    env: [{ name: "TOKEN", secret_id: "sec_1" }],
    install: { type: "npm", package: "@acme/linear", version: "1.0.0" },
    url: "",
    transport: "streamable_http",
    deliveryMode: "gateway",
    remoteMode: "standard",
    wsProvider: "tavily",
    wsSecretId: "",
    wsBaseUrl: "",
    wsMaxResults: 5,
    oauthIssuerUrl: "",
    oauthAuthUrl: "",
    oauthTokenUrl: "",
    oauthClientId: "",
    oauthClientSecretId: "",
    oauthScopesText: "",
    oauthTokenScope: "shared",
    headers: [],
    disabledToolsText: "",
    agents: ["claude-code"],
    mode: "default",
    jsonExtraFields: {},
  };

  it.each([
    [
      "identical clone",
      { ...BASE_DRAFT, env: [{ ...BASE_DRAFT.env[0]! }], agents: [...BASE_DRAFT.agents] },
      false,
    ],
    ["primitive string change", { ...BASE_DRAFT, description: "Edited" }, true],
    ["wsMaxResults NaN vs number", { ...BASE_DRAFT, wsMaxResults: Number.NaN }, true],
    ["env secret_id change", { ...BASE_DRAFT, env: [{ name: "TOKEN", secret_id: "sec_2" }] }, true],
    [
      "install version change",
      { ...BASE_DRAFT, install: { type: "npm", package: "@acme/linear", version: "2.0.0" } },
      true,
    ],
    ["install cleared", { ...BASE_DRAFT, install: null }, true],
    ["agents change", { ...BASE_DRAFT, agents: ["claude-code", "codex"] }, true],
    ["jsonExtraFields added", { ...BASE_DRAFT, jsonExtraFields: { timeout: 30000 } }, true],
  ] as [string, McpDraftSnapshot, boolean][])(
    "isMcpDraftDirty: %s -> %s",
    (_name, candidate, dirty) => {
      expect(isMcpDraftDirty(candidate, BASE_DRAFT)).toBe(dirty);
    },
  );

  it("treats NaN == NaN cleanly when baseline and current both have NaN wsMaxResults", () => {
    const nanBase = { ...BASE_DRAFT, wsMaxResults: Number.NaN };
    expect(isMcpDraftDirty({ ...nanBase }, nanBase)).toBe(false);
  });

  it.each([
    ["same top-level key order and values", { a: 1, b: 2 }, { a: 1, b: 2 }, false],
    ["reordered top-level keys", { a: 1, b: 2 }, { b: 2, a: 1 }, true],
    [
      "same nested key order and values",
      { nested: { a: 1, b: 2 }, list: [{ x: 1, y: 2 }] },
      { nested: { a: 1, b: 2 }, list: [{ x: 1, y: 2 }] },
      false,
    ],
    ["reordered nested object keys", { nested: { a: 1, b: 2 } }, { nested: { b: 2, a: 1 } }, true],
    [
      "reordered object keys inside array",
      { list: [{ x: 1, y: 2 }] },
      { list: [{ y: 2, x: 1 }] },
      true,
    ],
    [
      "undefined object property omitted like JSON.stringify",
      { a: 1, b: 2 },
      { a: 1, skipped: undefined, b: 2 },
      false,
    ],
    [
      "reordered keys even with omitted undefined property",
      { a: 1, b: 2 },
      { b: 2, skipped: undefined, a: 1 },
      true,
    ],
    [
      "undefined array element matches null like JSON.stringify",
      { arr: [1, null, 2] },
      { arr: [1, undefined, 2] },
      false,
    ],
    ["non-finite number matches null like JSON.stringify", { n: null }, { n: Number.NaN }, false],
    ["negative zero matches zero like JSON.stringify", { z: 0 }, { z: -0 }, false],
    [
      "callable objects with distinct toJSON results",
      { fn: Object.assign(() => {}, { toJSON: () => 1 }) },
      { fn: Object.assign(() => {}, { toJSON: () => 2 }) },
      true,
    ],
    [
      "callable objects with equal toJSON results",
      { fn: Object.assign(() => {}, { toJSON: () => 1 }) },
      { fn: Object.assign(() => {}, { toJSON: () => 1 }) },
      false,
    ],
    [
      "callable object with toJSON returning undefined vs returning a value",
      { fn: Object.assign(() => {}, { toJSON: () => undefined }) },
      { fn: Object.assign(() => {}, { toJSON: () => 1 }) },
      true,
    ],
    [
      "callable object with toJSON returning undefined omitted in object like JSON.stringify",
      { fn: Object.assign(() => {}, { toJSON: () => undefined }) },
      {},
      false,
    ],
    [
      "callable object with toJSON returning undefined becomes null in array",
      { arr: [Object.assign(() => {}, { toJSON: () => undefined })] },
      { arr: [null] },
      false,
    ],
    [
      "boxed primitives match their unboxed JSON values",
      { n: 42, s: "ok", b: false },
      { n: Object(42), s: Object("ok"), b: Object(false) },
      false,
    ],
    [
      "boxed primitive with overridden valueOf matches JSON.stringify ToNumber",
      { n: 2 },
      { n: Object.assign(Object(1), { valueOf: () => 2 }) },
      false,
    ],
    [
      "boxed primitive with overridden valueOf differs from original primitive",
      { n: 1 },
      { n: Object.assign(Object(1), { valueOf: () => 2 }) },
      true,
    ],
    [
      "boxed primitive with custom Symbol.toStringTag matches JSON.stringify",
      { n: 42 },
      { n: Object.assign(Object(42), { [Symbol.toStringTag]: "CustomNumber" }) },
      false,
    ],
    [
      "empty object with non-enumerable toJSON differs from plain empty object",
      {},
      Object.defineProperty({}, "toJSON", { value: () => ({ custom: 1 }) }),
      true,
    ],
  ] as [string, Record<string, unknown>, Record<string, unknown>, boolean][])(
    "isMcpDraftDirty jsonExtraFields JSON.stringify parity: %s -> %s",
    (_name, baseExtra, curExtra, expectedDirty) => {
      const base = { ...BASE_DRAFT, jsonExtraFields: baseExtra };
      const current = { ...BASE_DRAFT, jsonExtraFields: curExtra };
      expect(isMcpDraftDirty(current, base)).toBe(expectedDirty);
      expect(JSON.stringify(curExtra) !== JSON.stringify(baseExtra)).toBe(expectedDirty);
    },
  );

  it("renders null when closed (open=false) without fetching, then opens lazy body and submits cleanly", async () => {
    const user = userEvent.setup();
    const listSecrets = vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const createSpy = vi.spyOn(api.mcpServers, "create").mockResolvedValue({
      id: "mcp_lazy",
      scope: "tenant",
      name: "lazy-mcp",
      description: "",
      kind: "stdio",
      stdio: { command: "npx", args: [] },
      applicable_agents: [],
      status: "active",
      mode: "default",
      config_version: 1,
      created_by: "usr_1",
      created_at: "",
      updated_at: "",
    });
    const onClose = vi.fn();

    const { container, rerender } = renderWithQueryClient(
      <McpDialog open={false} tenant="acme" initial={null} onClose={onClose} />,
    );
    expect(container.firstChild).toBeNull();
    expect(listSecrets).not.toHaveBeenCalled();

    rerender(<McpDialog open tenant="acme" initial={null} onClose={onClose} />);
    await fillInput(user, await screen.findByLabelText("名称"), "lazy-mcp");
    await fillInput(user, screen.getByLabelText("命令"), "npx");
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(createSpy).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });

  it("tracks dirty -> revert -> clean and triggers 0 McpStdioFields re-renders or JSON.stringify calls on description keystrokes", async () => {
    renderCounts.stdioFields = 0;
    const user = userEvent.setup();
    const secrets = Array.from({ length: 500 }, (_, i) => ({
      id: `sec_${i}`,
      scope: "tenant",
      name: `secret-${i}`,
      type: "env",
      env_name: `SECRET_${i}`,
      file_name: "",
      description: "",
      allowed_project_ids: [],
      last4: "1234",
      created_by: "usr_1",
      created_at: "",
      updated_at: "",
    }));
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: secrets as never });
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [] });
    const onClose = vi.fn();

    renderWithQueryClient(
      <McpDialog
        tenant="acme"
        initial={{
          id: "mcp_edit",
          scope: "tenant",
          name: "stable-mcp",
          description: "Initial",
          kind: "stdio",
          stdio: { command: "npx", args: ["-y", "demo"], env: [{ name: "K", secret_id: "sec_1" }] },
          applicable_agents: [],
          status: "active",
          mode: "default",
          config_version: 1,
          created_by: "usr_1",
          created_at: "",
          updated_at: "",
        }}
        onClose={onClose}
      />,
    );

    const descInput = await screen.findByLabelText("说明");
    await waitFor(() => expect(api.secrets.list).toHaveBeenCalled());
    const stdioRendersAfterMount = renderCounts.stdioFields;
    const stringifySpy = vi.spyOn(JSON, "stringify");

    let val = "Initial";
    for (const ch of " edited") {
      val += ch;
      fireEvent.change(descInput, { target: { value: val } });
    }
    expect(renderCounts.stdioFields).toBe(stdioRendersAfterMount);
    expect(
      stringifySpy.mock.calls.filter(([arg]) => Array.isArray(arg) && arg.length > 10),
    ).toEqual([]);

    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeVisible();
    await user.click(screen.getAllByRole("button", { name: "取消" }).at(-1)!);
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());

    fireEvent.change(descInput, { target: { value: "Initial" } });
    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
