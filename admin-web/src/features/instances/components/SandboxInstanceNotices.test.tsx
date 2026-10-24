import type { components } from "@opengent/sdk";
import { render, screen } from "@testing-library/react";
import { expect, it } from "vite-plus/test";

import {
  InstanceEgressWarningAlert,
  SandboxUpgradePendingAlert,
} from "~/features/instances/components/SandboxInstanceNotices";

type Instance = components["schemas"]["Instance"];

const inst = (over: Partial<Instance>): Instance =>
  ({
    id: "ins_1",
    project_id: "prj_1",
    owner_id: "usr_1",
    name: "dev",
    state: "running",
    desired_state: "running",
    instance_class: "standard-2c4g",
    resources: { cpu_millis: 2000, memory_bytes: 4 << 30, disk_bytes: 20 << 30 },
    runtime_version_id: "rtv_new",
    status_reason: "",
    status_message: "",
    pinned: false,
    created_at: "2026-10-24T08:00:00Z",
    updated_at: "2026-10-24T08:00:00Z",
    ...over,
  }) as Instance;

it("shows nothing without warnings or pending upgrades", () => {
  const { container } = render(
    <>
      <InstanceEgressWarningAlert instance={inst({})} />
      <SandboxUpgradePendingAlert
        instance={inst({ sandbox: { wake: "warm", upgrade_apply: "on_rebuild" } })}
        runtimeVersion={(id) => id}
      />
    </>,
  );
  expect(container).toBeEmptyDOMElement();
});

it("shows the stored egress fallback warning with its reason", () => {
  render(
    <InstanceEgressWarningAlert
      instance={inst({
        egress_warning: {
          code: "egress_policy_fallback",
          reason: "tighten_timeout",
          target_id: "tgt_1",
          occurred_at: "2026-10-24T08:00:00Z",
        },
      })}
    />,
  );
  expect(screen.getByText("出站已收紧为只允许访问平台")).toBeVisible();
  expect(screen.getByText(/60 秒内未生效/)).toBeVisible();
});

it("marks an unenforced egress policy as destructive", () => {
  render(
    <InstanceEgressWarningAlert
      instance={inst({
        egress_warning: {
          code: "egress_policy_unenforced",
          reason: "minimal_policy_failed",
          occurred_at: "2026-10-24T08:00:00Z",
        },
      })}
    />,
  );
  expect(screen.getByText("出站规则无法执行，实例已停止")).toBeVisible();
});

it("explains both upgrade apply modes", () => {
  const names = (id: string) => (id === "rtv_old" ? "1.2.0" : id);
  const { rerender } = render(
    <SandboxUpgradePendingAlert
      instance={inst({
        sandbox: {
          wake: "warm",
          upgrade_apply: "on_rebuild",
          upgrade_pending: { apply: "on_rebuild", sandbox_runtime_version_id: "rtv_old" },
        },
      })}
      runtimeVersion={names}
    />,
  );
  expect(screen.getByText("升级待重建后生效")).toBeVisible();
  expect(screen.getByText(/1\.2\.0.*重建实例后/)).toBeVisible();
  rerender(
    <SandboxUpgradePendingAlert
      instance={inst({
        sandbox: {
          wake: "warm",
          upgrade_apply: "auto_rebuild",
          upgrade_pending: { apply: "auto_rebuild" },
        },
      })}
      runtimeVersion={names}
    />,
  );
  expect(screen.getByText(/升级前的版本.*自动重建/)).toBeVisible();
});
