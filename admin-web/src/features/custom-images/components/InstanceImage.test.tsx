import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import {
  imageInstancesQuery,
  type Instance,
  pendingImageId,
  usesImage,
} from "~/features/custom-images/api";
import {
  InstanceImage,
  InstanceImageAlert,
  involvesCustomImage,
} from "~/features/custom-images/components/InstanceImage";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, params }: { children?: ReactNode; params?: Record<string, string> }) => (
    <a href={`/${Object.values(params ?? {}).join("/")}`}>{children}</a>
  ),
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ACCESS: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const NOW = "2026-10-23T08:00:00Z";

const inst = (over: Partial<Instance>): Instance =>
  ({
    id: "ins_1",
    project_id: "prj_web",
    owner_id: "usr_1",
    name: "dev",
    state: "stopped",
    desired_state: "stopped",
    instance_class: "standard",
    resources: { cpu_millis: 2000, memory_bytes: 1, disk_bytes: 1 },
    runtime_version_id: "rtv_1",
    status_reason: "",
    status_message: "",
    created_at: NOW,
    updated_at: NOW,
    ...over,
  }) as Instance;

function wrap(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
}

const names = (id: string) => ({ cim_java: "Java 21", cim_go: "Go" })[id] ?? id;

beforeEach(() => mocks.access.mockReturnValue(ACCESS));
afterEach(() => vi.restoreAllMocks());

describe("pending image helpers", () => {
  it("distinguishes no change, back to standard and a target image", () => {
    expect(pendingImageId(inst({}))).toBeUndefined();
    expect(pendingImageId(inst({ pending_image: { custom_image_id: null } }))).toBeNull();
    expect(pendingImageId(inst({ pending_image: { custom_image_id: "cim_go" } }))).toBe("cim_go");
    expect(usesImage(inst({ custom_image_id: "cim_java" }), "cim_java")).toBe(true);
    expect(usesImage(inst({ pending_image: { custom_image_id: "cim_go" } }), "cim_go")).toBe(true);
    expect(usesImage(inst({ custom_image_id: "cim_java" }), "cim_go")).toBe(false);
  });

  it("lists the instances using an image through the server-side filter", async () => {
    const list = vi.spyOn(api.instances, "list").mockResolvedValue({
      items: [inst({ id: "ins_a", custom_image_id: "cim_java" })],
      next_page_token: "p2",
    });
    const client = new QueryClient();
    const out = await client.fetchQuery(imageInstancesQuery("acme", "cim_java", "p1"));
    expect(out.items.map((i) => i.id)).toEqual(["ins_a"]);
    expect(out.next_page_token).toBe("p2");
    expect(list).toHaveBeenCalledTimes(1);
    expect(list).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      query: { scope: "tenant", custom_image_id: "cim_java", page_size: 50, page_token: "p1" },
    });
  });

  it("treats an image warning as involving custom images", () => {
    expect(involvesCustomImage(inst({}))).toBe(false);
    expect(
      involvesCustomImage(
        inst({
          image_warning: {
            code: "custom_image_unavailable",
            custom_image_id: "cim_java",
            reason: "build_failed",
            occurred_at: NOW,
          },
        }),
      ),
    ).toBe(true);
  });
});

describe("InstanceImage", () => {
  it("shows the standard image", () => {
    wrap(<InstanceImage tenant="acme" instance={inst({})} imageName={names} />);
    expect(screen.getByText("平台标准镜像")).toBeVisible();
  });

  it("shows the custom image, its build and a pending switch", () => {
    wrap(
      <InstanceImage
        tenant="acme"
        instance={inst({
          custom_image_id: "cim_java",
          custom_image_build_id: "cib_9",
          pending_image: { custom_image_id: "cim_go" },
        })}
        imageName={names}
        showBuild
      />,
    );
    expect(screen.getByRole("link", { name: "Java 21" })).toHaveAttribute("href", "/acme/cim_java");
    expect(screen.getByRole("link", { name: "cib_9" })).toHaveAttribute("href", "/acme/cib_9");
    expect(screen.getByText("待生效：Go")).toBeVisible();
    expect(screen.queryByText("空闲时由平台重启生效")).toBeNull();
  });

  it("marks a revision published with when_idle", () => {
    wrap(
      <InstanceImage
        tenant="acme"
        instance={inst({
          custom_image_id: "cim_java",
          pending_image: { custom_image_id: "cim_java", when_idle: true },
        })}
        imageName={names}
      />,
    );
    expect(screen.getByText("待生效：Java 21")).toBeVisible();
    expect(screen.getByText("空闲时由平台重启生效")).toBeVisible();
  });
});

describe("InstanceImageAlert", () => {
  const warning = {
    code: "custom_image_unavailable" as const,
    custom_image_id: "cim_java",
    runtime_version_id: "rtv_2",
    reason: "build_failed",
    occurred_at: NOW,
  };

  it("explains a pending automatic fallback from the instance's image warning", () => {
    const audit = vi.spyOn(api.auditLogs, "list");
    wrap(
      <InstanceImageAlert
        instance={inst({
          custom_image_id: "cim_java",
          pending_image: { custom_image_id: null },
          image_warning: warning,
        })}
        imageName={names}
      />,
    );
    expect(screen.getByText("自定义镜像不可用，将回退到平台标准镜像")).toBeVisible();
    expect(screen.getByText(/重建失败/)).toBeVisible();
    expect(audit).not.toHaveBeenCalled();
  });

  it("explains an applied fallback with the image name", () => {
    mocks.access.mockReturnValue({
      ...ACCESS,
      tenantRole: "member",
      managedProjectIds: ["prj_web"],
    });
    wrap(
      <InstanceImageAlert
        instance={inst({ image_warning: { ...warning, reason: "build_timeout" } })}
        imageName={names}
      />,
    );
    expect(screen.getByText("已回退到平台标准镜像")).toBeVisible();
    expect(screen.getByText(/Java 21/)).toBeVisible();
    expect(screen.getByText(/重建超过 24 小时未就绪/)).toBeVisible();
  });

  it("shows a plain pending switch without a warning", () => {
    wrap(
      <InstanceImageAlert
        instance={inst({ custom_image_id: "cim_java", pending_image: { custom_image_id: null } })}
      />,
    );
    expect(screen.getByText("下次启动将改用平台标准镜像")).toBeVisible();
  });

  it("renders nothing without a switch back to the standard image", () => {
    const { container } = render(
      <QueryClientProvider client={new QueryClient()}>
        <InstanceImageAlert instance={inst({ custom_image_id: "cim_java" })} />
      </QueryClientProvider>,
    );
    expect(container).toBeEmptyDOMElement();
  });
});
