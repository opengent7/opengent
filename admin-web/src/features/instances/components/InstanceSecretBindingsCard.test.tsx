import { type components, OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import { InstanceSecretBindingsCard } from "~/features/instances/components/InstanceSecretBindingsCard";
import { i18n } from "~/i18n";

type Instance = components["schemas"]["Instance"];
type Secret = components["schemas"]["Secret"];

function makeSecrets(count: number): Secret[] {
  return Array.from({ length: count }, (_, i) => ({
    id: `sec_${i}`,
    scope: "project",
    project_id: "prj_1",
    name: `secret-${String(i).padStart(4, "0")}`,
    type: "env",
    env_name: `SECRET_ENV_${i}`,
    file_name: "",
    description: `Secret ${i}`,
    allowed_project_ids: [],
    last4: "abcd",
    created_by: "usr_owner",
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-01T00:00:00Z",
  }));
}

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
  expect(listSecrets).toHaveBeenCalledWith({
    headers: { "X-OpenGent-Tenant": "acme" },
    query: { project_id: "prj_1" },
    signal: expect.any(AbortSignal),
  });
  expect(screen.getByText("GH_TOKEN")).toBeVisible();
  expect(screen.getByText("****9f3a")).toBeVisible();
  expect(screen.getByText("/run/opengent/secrets/npmrc")).toBeVisible();
  expect(screen.getByText("****12cd")).toBeVisible();
  expect(screen.getByText("项目")).toBeVisible();
  expect(screen.getByText("个人")).toBeVisible();
  expect(screen.getByText("租户")).toBeVisible();
  expect(screen.getByText("revoked-tenant-secret")).toBeVisible();
  expect(screen.getByText("当前不可用")).toBeVisible();
  expect(screen.queryByText("openai-provider-key")).not.toBeInTheDocument();
  expect(screen.getByText(/密钥绑定的变更在下次重启后生效/)).toBeVisible();

  const fileSwitch = screen.getByRole("switch", { name: "启用或停用密钥绑定 npmrc" });
  expect(fileSwitch).not.toBeChecked();
  await user.click(fileSwitch);

  await waitFor(() =>
    expect(setBindings).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { secret_ids: ["sec_env", "sec_file"] },
    }),
  );
  await waitFor(() => expect(listBindings).toHaveBeenCalledTimes(2));
  expect(fileSwitch).toBeChecked();

  await user.click(screen.getByRole("switch", { name: "启用或停用密钥绑定 github-token" }));
  await waitFor(() =>
    expect(setBindings).toHaveBeenLastCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { secret_ids: ["sec_file"] },
    }),
  );
  await waitFor(() => expect(listBindings).toHaveBeenCalledTimes(3));
  expect(screen.getByRole("switch", { name: "启用或停用密钥绑定 github-token" })).not.toBeChecked();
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
  expect(screen.queryByText(/下次重启后生效/)).not.toBeInTheDocument();

  await user.click(screen.getByRole("switch", { name: "启用或停用密钥绑定 my-openai-key" }));
  expect(await screen.findByText(/环境变量 OPENAI_API_KEY 由平台设置，用于访问模型/)).toBeVisible();
});

it.each([
  { count: 0, expectSearch: false, initialRows: 0, expectShowMore: false },
  { count: 20, expectSearch: false, initialRows: 20, expectShowMore: false },
  { count: 50, expectSearch: true, initialRows: 50, expectShowMore: false },
  { count: 51, expectSearch: true, initialRows: 50, expectShowMore: true },
  { count: 500, expectSearch: true, initialRows: 50, expectShowMore: true },
])(
  "handles $count secret bindings with progressive batching and conditional search",
  async ({ count, expectSearch, initialRows, expectShowMore }) => {
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: makeSecrets(count) });
    vi.spyOn(api.secrets, "listInstanceBindings").mockResolvedValue({ items: [] });

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={client}>
        <InstanceSecretBindingsCard tenant="acme" instance={STOPPED_INSTANCE} isOwner />
      </QueryClientProvider>,
    );

    if (count === 0) {
      expect(await screen.findByText(i18n.t("instances:secretBindings.empty"))).toBeVisible();
    } else {
      expect(await screen.findByText("secret-0000")).toBeVisible();
    }

    expect(container.querySelectorAll("li")).toHaveLength(initialRows);
    const search = screen.queryByLabelText(i18n.t("instances:secretBindings.searchPlaceholder"));
    expect(Boolean(search)).toBe(expectSearch);
    const showMore = screen.queryByRole("button", { name: i18n.t("common:actions.showMore") });
    expect(Boolean(showMore)).toBe(expectShowMore);
  },
);

it("paginates, searches 500 secrets, and preserves hidden bound secret IDs when toggling a filtered item", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.secrets, "list").mockResolvedValue({ items: makeSecrets(500) });
  vi.spyOn(api.secrets, "listInstanceBindings").mockResolvedValue({
    items: [
      {
        secret_id: "sec_0",
        name: "secret-0000",
        scope: "project",
        type: "env",
        usable: true,
      },
      {
        secret_id: "sec_250",
        name: "secret-0250",
        scope: "project",
        type: "env",
        usable: true,
      },
    ],
  });
  const setBindings = vi.spyOn(api.secrets, "setInstanceBindings").mockResolvedValue({
    items: [
      {
        secret_id: "sec_0",
        name: "secret-0000",
        scope: "project",
        type: "env",
        usable: true,
      },
      {
        secret_id: "sec_250",
        name: "secret-0250",
        scope: "project",
        type: "env",
        usable: true,
      },
      {
        secret_id: "sec_499",
        name: "secret-0499",
        scope: "project",
        type: "env",
        usable: true,
      },
    ],
  });

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={client}>
      <InstanceSecretBindingsCard tenant="acme" instance={STOPPED_INSTANCE} isOwner />
    </QueryClientProvider>,
  );

  expect(await screen.findByText("secret-0000")).toBeVisible();
  expect(container.querySelectorAll("li")).toHaveLength(50);

  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
  expect(container.querySelectorAll("li")).toHaveLength(100);
  expect(screen.getByText("secret-0099")).toBeVisible();

  const searchInput = screen.getByLabelText(i18n.t("instances:secretBindings.searchPlaceholder"));
  await fillInput(user, searchInput, "secret-0499");
  expect(await screen.findByText("secret-0499")).toBeVisible();
  expect(container.querySelectorAll("li")).toHaveLength(1);

  await user.click(
    screen.getByRole("switch", {
      name: i18n.t("instances:secretBindings.toggle", { name: "secret-0499" }),
    }),
  );
  await waitFor(() =>
    expect(setBindings).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { secret_ids: ["sec_0", "sec_250", "sec_499"] },
    }),
  );

  await user.clear(searchInput);
  await fillInput(user, searchInput, "no-such-secret");
  expect(await screen.findByText(i18n.t("common:table.noMatch"))).toBeVisible();
  await user.click(screen.getAllByRole("button", { name: i18n.t("common:actions.clear") }).at(-1)!);
  expect(await screen.findByText("secret-0000")).toBeVisible();
  expect(container.querySelectorAll("li")).toHaveLength(50);
});
