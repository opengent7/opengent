import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import {
  GATEWAY_TEST_TENANT,
  renderGatewaySettingsDrawer,
} from "~/features/settings/components/gatewaySettings.fixtures";
import {
  memberLimitValid,
  type ModelKeySwitches,
  modelKeySwitchesDirty,
  ModelKeySwitchesFields,
  modelKeySwitchesFrom,
} from "~/features/settings/components/ModelKeySwitchesFields";

const TENANT = {
  ...GATEWAY_TEST_TENANT,
  security_policy: {
    ...GATEWAY_TEST_TENANT.security_policy,
    allow_model_virtual_keys: true,
  },
};

afterEach(() => vi.restoreAllMocks());

function renderDrawer(tenant = TENANT) {
  return renderGatewaySettingsDrawer(tenant);
}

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

it("saves who may issue and the per-member limit with immediate non-empty and blur-guarded empty validation", async () => {
  const user = userEvent.setup();
  const save = renderDrawer();
  expect(screen.getByRole("combobox", { name: "谁能签发" })).toHaveTextContent(
    "项目的任何成员（默认）",
  );
  expect(screen.queryByRole("switch", { name: "允许项目管理员放宽本项目" })).toBeNull();
  const limit = screen.getByLabelText("每人有效 Key 数上限");
  expect(limit).toHaveValue("20");
  await user.clear(limit);
  expect(screen.queryByText("请输入 1 到 1000 之间的整数。")).toBeNull();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await fillInput(user, limit, "0");
  expect(screen.getByText("请输入 1 到 1000 之间的整数。")).toBeVisible();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.clear(limit);
  await fillInput(user, limit, "5");
  await user.click(screen.getByRole("combobox", { name: "谁能签发" }));
  await user.click(await screen.findByRole("option", { name: "只限项目管理员" }));
  expect(screen.getByRole("switch", { name: "允许项目管理员放宽本项目" })).toBeVisible();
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

it("shows the loosen switch only when issuers is project_admins and saves it (item 157)", async () => {
  const user = userEvent.setup();
  const save = renderDrawer({
    ...TENANT,
    security_policy: {
      ...TENANT.security_policy,
      model_virtual_key_issuers: "project_admins",
    },
  });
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

it("reads and saves the continuation model-name rule from the runtime advanced section (item 191)", async () => {
  const user = userEvent.setup();
  const save = renderDrawer();
  await user.click(screen.getByRole("button", { name: "更多运行选项" }));
  const select = screen.getByRole("combobox", { name: "续接会话换模型时的处理" });
  expect(select).toHaveTextContent("拒绝（默认）");
  await user.click(select);
  await user.click(await screen.findByRole("option", { name: "忽略模型名，按原会话继续" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: expect.objectContaining({
        continuation_model_mismatch: "ignore",
      }),
    }),
  );
});

it("auto-expands the runtime advanced section when continuation rule is non-default and shows saved loosen switch", () => {
  renderDrawer({
    ...TENANT,
    security_policy: {
      ...TENANT.security_policy,
      continuation_model_mismatch: "ignore",
      model_virtual_key_issuers: "project_admins",
      model_virtual_key_project_admins_loosen: true,
    },
  });
  expect(screen.getByRole("combobox", { name: "续接会话换模型时的处理" })).toHaveTextContent(
    "忽略模型名，按原会话继续",
  );
  expect(screen.getByRole("switch", { name: "允许项目管理员放宽本项目" })).toBeChecked();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
});

it("shows invalid non-empty member limit immediately while waiting for blur on empty input", async () => {
  const user = userEvent.setup();
  function Harness() {
    const [value, setValue] = useState<ModelKeySwitches>({
      issuers: "all_members",
      memberLimit: "20",
      projectAdminsLoosen: false,
    });
    return <ModelKeySwitchesFields value={value} onChange={setValue} />;
  }
  render(<Harness />);
  const limit = screen.getByLabelText("每人有效 Key 数上限");
  await user.clear(limit);
  expect(limit).toHaveFocus();
  expect(screen.queryByText("请输入 1 到 1000 之间的整数。")).toBeNull();

  await fillInput(user, limit, "0");
  expect(limit).toHaveFocus();
  expect(screen.getByText("请输入 1 到 1000 之间的整数。")).toBeVisible();

  await user.clear(limit);
  expect(limit).toHaveFocus();
  expect(screen.queryByText("请输入 1 到 1000 之间的整数。")).toBeNull();

  await user.tab();
  expect(screen.getByText("请输入 1 到 1000 之间的整数。")).toBeVisible();

  await fillInput(user, limit, "10");
  expect(screen.queryByText("请输入 1 到 1000 之间的整数。")).toBeNull();
});
