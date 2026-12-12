import { type components, OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { InstanceSecretBindingsCard } from "~/features/instances/components/InstanceSecretBindingsCard";

type Instance = components["schemas"]["Instance"];

const RUNNING_INSTANCE: Instance = {
  id: "ins_1",
  project_id: "prj_1",
  owner_id: "usr_owner",
  name: "dev-box",
  state: "running",
  desired_state: "running",
  instance_class: "standard",
  resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
  runtime_version_id: "rtv_1",
  status_reason: "",
  status_message: "",
  pinned: false,
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
};

const STOPPED_INSTANCE: Instance = {
  ...RUNNING_INSTANCE,
  state: "stopped",
  desired_state: "stopped",
};

afterEach(() => {
  vi.restoreAllMocks();
});

it("renders nothing and does not query secrets or bindings for non-owners", () => {
  const listSecrets = vi.spyOn(api.secrets, "list");
  const listBindings = vi.spyOn(api.secrets, "listInstanceBindings");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={client}>
      <InstanceSecretBindingsCard tenant="acme" instance={RUNNING_INSTANCE} isOwner={false} />
    </QueryClientProvider>,
  );

  expect(container.firstChild).toBeNull();
  expect(listSecrets).not.toHaveBeenCalled();
  expect(listBindings).not.toHaveBeenCalled();
});

it("lists bindable secrets excluding api_key, shows metadata and unusable badge, and toggles bindings via PUT", async () => {
  const user = userEvent.setup();
  const listSecrets = vi.spyOn(api.secrets, "list").mockResolvedValue({
    items: [
      {
        id: "sec_env",
        scope: "project",
        project_id: "prj_1",
        name: "github-token",
        type: "env",
        env_name: "GH_TOKEN",
        file_name: "",
        description: "CI bot",
        allowed_project_ids: [],
        last4: "9f3a",
        created_by: "usr_owner",
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-01T00:00:00Z",
      },
      {
        id: "sec_file",
        scope: "user",
        owner_id: "usr_owner",
        name: "npmrc",
        type: "file",
        env_name: "",
        file_name: "npmrc",
        description: "",
        allowed_project_ids: [],
        last4: "12cd",
        created_by: "usr_owner",
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-01T00:00:00Z",
      },
      {
        id: "sec_apikey",
        scope: "tenant",
        name: "openai-provider-key",
        type: "api_key",
        env_name: "",
        file_name: "",
        description: "",
        allowed_project_ids: [],
        last4: "xxxx",
        created_by: "usr_admin",
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-01T00:00:00Z",
      },
    ],
  });
  const afterAdd = {
    items: [
      {
        secret_id: "sec_env",
        name: "github-token",
        scope: "project" as const,
        type: "env" as const,
        usable: true,
      },
      {
        secret_id: "sec_stale",
        name: "revoked-tenant-secret",
        scope: "tenant" as const,
        type: "env" as const,
        usable: false,
      },
      {
        secret_id: "sec_file",
        name: "npmrc",
        scope: "user" as const,
        type: "file" as const,
        usable: true,
      },
    ],
  };
  const afterRemove = {
    items: [
      {
        secret_id: "sec_stale",
        name: "revoked-tenant-secret",
        scope: "tenant" as const,
        type: "env" as const,
        usable: false,
      },
      {
        secret_id: "sec_file",
        name: "npmrc",
        scope: "user" as const,
        type: "file" as const,
        usable: true,
      },
    ],
  };
  const listBindings = vi
    .spyOn(api.secrets, "listInstanceBindings")
    .mockResolvedValueOnce({
      items: [
        {
          secret_id: "sec_env",
          name: "github-token",
          scope: "project",
          type: "env",
          usable: true,
        },
        {
          secret_id: "sec_stale",
          name: "revoked-tenant-secret",
          scope: "tenant",
          type: "env",
          usable: false,
        },
      ],
    })
    .mockResolvedValueOnce(afterAdd)
    .mockResolvedValueOnce(afterRemove);
  const setBindings = vi
    .spyOn(api.secrets, "setInstanceBindings")
    .mockResolvedValueOnce(afterAdd)
    .mockResolvedValueOnce(afterRemove);

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <InstanceSecretBindingsCard tenant="acme" instance={RUNNING_INSTANCE} isOwner />
    </QueryClientProvider>,
  );

  expect(await screen.findByText("github-token")).toBeVisible();
  expect(listSecrets).toHaveBeenCalledWith({ query: { project_id: "prj_1" } });
  expect(screen.getByText("GH_TOKEN")).toBeVisible();
  expect(screen.getByText("••••9f3a")).toBeVisible();
  expect(screen.getByText("/run/opengent/secrets/npmrc")).toBeVisible();
  expect(screen.getByText("••••12cd")).toBeVisible();
  expect(screen.getByText("项目")).toBeVisible();
  expect(screen.getByText("个人")).toBeVisible();
  expect(screen.getByText("租户")).toBeVisible();
  expect(screen.getByText("revoked-tenant-secret")).toBeVisible();
  expect(screen.getByText("当前不可用")).toBeVisible();
  expect(screen.queryByText("openai-provider-key")).not.toBeInTheDocument();
  expect(screen.getByText(/实例当前正在运行.*下次重启实例后生效/)).toBeVisible();

  const fileSwitch = screen.getByRole("switch", { name: "切换密钥 npmrc 绑定状态" });
  expect(fileSwitch).not.toBeChecked();
  await user.click(fileSwitch);

  await waitFor(() =>
    expect(setBindings).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { secret_ids: ["sec_env", "sec_stale", "sec_file"] },
    }),
  );
  await waitFor(() => expect(listBindings).toHaveBeenCalledTimes(2));
  expect(fileSwitch).toBeChecked();

  await user.click(screen.getByRole("switch", { name: "切换密钥 github-token 绑定状态" }));
  await waitFor(() =>
    expect(setBindings).toHaveBeenLastCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { secret_ids: ["sec_stale", "sec_file"] },
    }),
  );
  await waitFor(() => expect(listBindings).toHaveBeenCalledTimes(3));
  expect(screen.getByRole("switch", { name: "切换密钥 github-token 绑定状态" })).not.toBeChecked();
});

it("hides the running-instance restart hint when stopped and surfaces managed_model_env errors gracefully", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.secrets, "list").mockResolvedValue({
    items: [
      {
        id: "sec_openai",
        scope: "user",
        owner_id: "usr_owner",
        name: "my-openai-key",
        type: "env",
        env_name: "OPENAI_API_KEY",
        file_name: "",
        description: "",
        allowed_project_ids: [],
        last4: "abcd",
        created_by: "usr_owner",
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-01T00:00:00Z",
      },
    ],
  });
  vi.spyOn(api.secrets, "listInstanceBindings").mockResolvedValue({ items: [] });
  vi.spyOn(api.secrets, "setInstanceBindings").mockRejectedValue(
    new OpenGentApiError(
      400,
      "INVALID_ARGUMENT",
      "secret sets OPENAI_API_KEY, which the platform manages",
      { field: "secret_ids", reason: "managed_model_env", env_name: "OPENAI_API_KEY" },
    ),
  );

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <InstanceSecretBindingsCard tenant="acme" instance={STOPPED_INSTANCE} isOwner />
    </QueryClientProvider>,
  );

  expect(await screen.findByText("my-openai-key")).toBeVisible();
  expect(screen.queryByText(/下次重启实例后生效/)).not.toBeInTheDocument();

  await user.click(screen.getByRole("switch", { name: "切换密钥 my-openai-key 绑定状态" }));
  expect(await screen.findByText(/环境变量 OPENAI_API_KEY 由平台托管用于模型访问/)).toBeVisible();
});
