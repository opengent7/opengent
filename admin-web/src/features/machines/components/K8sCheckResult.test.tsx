import type { components } from "@opengent/sdk";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vite-plus/test";

import { K8sCheckResult } from "~/features/machines/components/K8sCredentialForm";

type Check = components["schemas"]["K8sCredentialCheck"];

const check = (over: Partial<Check>): Check => ({
  ok: true,
  reachable: true,
  version: "v1.31.2",
  missing: [],
  storage_classes: ["local-path"],
  runtime_classes: [],
  warnings: [],
  checked_at: "2026-10-23T08:00:00Z",
  ...over,
});

describe("K8sCheckResult", () => {
  it("shows a healthy check without warnings", () => {
    render(<K8sCheckResult check={check({})} />);
    expect(screen.getByText("校验通过（v1.31.2）")).toBeVisible();
    expect(screen.queryByText("自定义镜像的实例无法在该集群启动")).toBeNull();
  });

  it("shows the custom image pull secret warning next to a healthy check", () => {
    render(
      <K8sCheckResult
        check={check({
          warnings: [
            {
              code: "custom_image_pull_secret",
              message: "server text",
              detail: "the tunnel component may not create og-registry",
            },
          ],
        })}
      />,
    );
    expect(screen.getByText("校验通过（v1.31.2）")).toBeVisible();
    expect(screen.getByText("自定义镜像的实例无法在该集群启动")).toBeVisible();
    expect(screen.getByText(/重新获取 RBAC 清单并在集群中执行/)).toBeVisible();
    expect(screen.getByText("the tunnel component may not create og-registry")).toBeVisible();
    // 已知代码使用界面语言的文案，不显示服务端说明。
    expect(screen.queryByText("server text")).toBeNull();
  });

  it("falls back to the server message for unknown warnings and older results", () => {
    render(
      <K8sCheckResult
        check={check({ warnings: [{ code: "future_warning", message: "服务端说明" }] })}
      />,
    );
    expect(screen.getByText("集群告警")).toBeVisible();
    expect(screen.getByText("服务端说明")).toBeVisible();
    // 在线轮换被拒绝时错误详情中的校验结果可能没有 warnings。
    const { warnings: _, ...legacy } = check({});
    render(<K8sCheckResult check={legacy as Check} />);
    expect(screen.getAllByText("校验通过（v1.31.2）")).toHaveLength(2);
  });
});
