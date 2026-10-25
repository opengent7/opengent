import type { components } from "@opengent/sdk";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vite-plus/test";

import {
  visibilitySwitchesDirty,
  visibilitySwitchesFrom,
  VisibilitySwitchesFields,
} from "~/features/settings/components/VisibilitySwitchesFields";

type Policy = components["schemas"]["TenantSecurityPolicy"];
const base: Policy = { min_sandbox_level: "standard", allow_member_capabilities: true };

it("defaults both switches to off when an older server omits them", () => {
  expect(visibilitySwitchesFrom(base)).toEqual({
    hide_tenant_egress_rules: false,
    targets_require_project_membership: false,
  });
  expect(visibilitySwitchesDirty(visibilitySwitchesFrom(base), base)).toBe(false);
  expect(
    visibilitySwitchesDirty(
      { hide_tenant_egress_rules: true, targets_require_project_membership: false },
      base,
    ),
  ).toBe(true);
});

it("turns on hiding tenant egress rules and machines", async () => {
  const user = userEvent.setup();
  const onChange = vi.fn();
  render(<VisibilitySwitchesFields value={visibilitySwitchesFrom(base)} onChange={onChange} />);
  const egress = screen.getByRole("switch", { name: "对成员隐藏租户级出站规则" });
  const machines = screen.getByRole("switch", { name: "只对项目成员显示机器" });
  expect(egress).not.toBeChecked();
  expect(machines).not.toBeChecked();
  await user.click(egress);
  expect(onChange).toHaveBeenLastCalledWith({
    hide_tenant_egress_rules: true,
    targets_require_project_membership: false,
  });
  await user.click(machines);
  expect(onChange).toHaveBeenLastCalledWith({
    hide_tenant_egress_rules: false,
    targets_require_project_membership: true,
  });
});
