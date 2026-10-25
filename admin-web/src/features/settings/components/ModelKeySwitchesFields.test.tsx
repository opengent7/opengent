import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  memberLimitValid,
  modelKeySwitchesDirty,
  modelKeySwitchesFrom,
} from "~/features/settings/components/ModelKeySwitchesFields";
import { SecurityCard } from "~/features/settings/components/SecurityCard";

const TENANT = {
  id: "tnt_acme",
  slug: "acme",
  name: "Acme",
  status: "active",
  plan_id: "pln_default",
  default_locale: "zh-CN",
  default_timezone: "UTC",
  quota_overrides: {},
  quotas: {},
  branding: {},
  security_policy: { min_sandbox_level: "standard", allow_member_capabilities: true },
  created_at: "2026-10-24T08:00:00Z",
} as components["schemas"]["Tenant"];

afterEach(() => vi.restoreAllMocks());

it("reads defaults, compares and validates", () => {
  expect(
    modelKeySwitchesFrom({ min_sandbox_level: "standard", allow_member_capabilities: true }),
  ).toEqual({
    issuers: "all_members",
    memberLimit: "20",
    projectAdminsLoosen: false,
  });
  const policy = TENANT.security_policy;
  expect(
    modelKeySwitchesDirty(
      { issuers: "all_members", memberLimit: "20", projectAdminsLoosen: false },
      policy,
    ),
  ).toBe(false);
  expect(
    modelKeySwitchesDirty(
      { issuers: "project_admins", memberLimit: "20", projectAdminsLoosen: false },
      policy,
    ),
  ).toBe(true);
  expect(
    modelKeySwitchesDirty(
      { issuers: "all_members", memberLimit: "5", projectAdminsLoosen: false },
      policy,
    ),
  ).toBe(true);
  expect(
    modelKeySwitchesDirty(
      { issuers: "all_members", memberLimit: "20", projectAdminsLoosen: true },
      policy,
    ),
  ).toBe(true);
  for (const bad of ["0", "1001", "", "2.5", "-1"]) {
    expect(
      memberLimitValid({ issuers: "all_members", memberLimit: bad, projectAdminsLoosen: false }),
    ).toBe(false);
  }
  for (const ok of ["1", "20", "1000"]) {
    expect(
      memberLimitValid({ issuers: "all_members", memberLimit: ok, projectAdminsLoosen: false }),
    ).toBe(true);
  }
});

it("saves who may issue and the per-member limit with the security policy", async () => {
  const user = userEvent.setup();
  const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(TENANT);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <SecurityCard tenant={TENANT} />
    </QueryClientProvider>,
  );
  expect(screen.getByRole("combobox", { name: "谁能签发" })).toHaveTextContent(
    "项目的任何成员（默认）",
  );
  const limit = screen.getByLabelText("每人有效 Key 数上限");
  expect(limit).toHaveValue("20");
  await user.clear(limit);
  await user.type(limit, "0");
  expect(screen.getByText("请输入 1 到 1000 之间的整数。")).toBeVisible();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.clear(limit);
  await user.type(limit, "5");
  await user.click(screen.getByRole("combobox", { name: "谁能签发" }));
  await user.click(await screen.findByRole("option", { name: "只限项目管理员" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: expect.objectContaining({
        model_virtual_key_issuers: "project_admins",
        model_virtual_key_member_limit: 5,
      }),
    }),
  );
});

function renderCard(tenant = TENANT) {
  const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(tenant);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <SecurityCard tenant={tenant} />
    </QueryClientProvider>,
  );
  return save;
}

it("lets project admins loosen their project only when switched on (item 157)", async () => {
  const user = userEvent.setup();
  const save = renderCard();
  const loosen = screen.getByRole("switch", { name: "允许项目管理员放宽本项目" });
  expect(loosen).not.toBeChecked();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.click(loosen);
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: expect.objectContaining({ model_virtual_key_project_admins_loosen: true }),
    }),
  );
});

it("reads and saves the continuation model-name rule (item 191)", async () => {
  const user = userEvent.setup();
  const save = renderCard();
  const select = screen.getByRole("combobox", { name: "会话续接的模型名不一致时" });
  expect(select).toHaveTextContent("拒绝（默认）");
  await user.click(select);
  await user.click(await screen.findByRole("option", { name: "忽略模型名，按原会话继续" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: expect.objectContaining({
        continuation_model_mismatch: "ignore",
        model_virtual_key_project_admins_loosen: false,
      }),
    }),
  );
});

it("shows the saved continuation rule and loosen switch", () => {
  renderCard({
    ...TENANT,
    security_policy: {
      ...TENANT.security_policy,
      continuation_model_mismatch: "ignore",
      model_virtual_key_project_admins_loosen: true,
    },
  });
  expect(screen.getByRole("combobox", { name: "会话续接的模型名不一致时" })).toHaveTextContent(
    "忽略模型名，按原会话继续",
  );
  expect(screen.getByRole("switch", { name: "允许项目管理员放宽本项目" })).toBeChecked();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
});
