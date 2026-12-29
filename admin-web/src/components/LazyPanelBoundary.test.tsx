import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentType } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { LazyDeferredDialog, LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { MarketplaceInstallDialog } from "~/features/capabilities/components/MarketplaceInstallDialog";
import { GatewaySettingsDrawer } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { PluginsDrawerButton } from "~/features/model-gateway/components/PluginsDrawer";
import { i18n, loadLocale } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
  useMatch: () => undefined,
}));

type PanelProps = { label: string };

function SamplePanel({ label }: PanelProps) {
  return <div data-testid="loaded-panel">{label}</div>;
}

function SampleDialog({ label }: PanelProps) {
  return (
    <div role="dialog" aria-label={label}>
      <span>{label}</span>
    </div>
  );
}

afterEach(async () => {
  cleanup();
  vi.restoreAllMocks();
  await loadLocale("zh-CN");
});

describe("LazyPanelBoundary", () => {
  it("renders fallback while loading, resolves cleanly, and caches subsequent mounts", async () => {
    let resolveChunk!: (mod: { default: ComponentType<PanelProps> }) => void;
    const load = vi.fn(
      () =>
        new Promise<{ default: ComponentType<PanelProps> }>((resolve) => {
          resolveChunk = resolve;
        }),
    );

    const { rerender } = render(
      <LazyPanelBoundary
        load={load}
        componentProps={{ label: "已加载面板" }}
        fallback={<div data-testid="panel-skeleton">loading</div>}
      />,
    );

    expect(screen.getByTestId("panel-skeleton")).toBeVisible();
    resolveChunk({ default: SamplePanel });
    expect(await screen.findByTestId("loaded-panel")).toHaveTextContent("已加载面板");
    expect(load).toHaveBeenCalledTimes(1);

    rerender(<div />);
    rerender(
      <LazyPanelBoundary
        load={load}
        componentProps={{ label: "缓存命中" }}
        fallback={<div data-testid="panel-skeleton">loading</div>}
      />,
    );
    expect(screen.getByTestId("loaded-panel")).toHaveTextContent("缓存命中");
    expect(load).toHaveBeenCalledTimes(1);
  });

  it("ensures deferred i18n namespaces before rendering the panel component", async () => {
    i18n.removeResourceBundle("zh-CN", "visibilitySwitches");
    expect(i18n.hasResourceBundle("zh-CN", "visibilitySwitches")).toBe(false);

    const load = vi.fn(async () => ({ default: SamplePanel }));
    render(
      <LazyPanelBoundary
        load={load}
        namespaces={["visibilitySwitches"]}
        componentProps={{ label: "带命名空间" }}
      />,
    );

    expect(await screen.findByTestId("loaded-panel")).toHaveTextContent("带命名空间");
    expect(i18n.hasResourceBundle("zh-CN", "visibilitySwitches")).toBe(true);
  });

  it("catches chunk load failures without crashing siblings and recovers on retry", async () => {
    const user = userEvent.setup();
    let attempt = 0;
    const load = vi.fn(async () => {
      attempt += 1;
      if (attempt === 1) throw new TypeError("Failed to fetch dynamically imported module");
      return { default: SamplePanel };
    });

    render(
      <div>
        <div data-testid="sibling-ok">页面正常</div>
        <LazyPanelBoundary load={load} componentProps={{ label: "恢复成功" }} />
      </div>,
    );

    expect(await screen.findByRole("alert")).toBeVisible();
    expect(screen.getByTestId("sibling-ok")).toBeVisible();

    await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
    expect(await screen.findByTestId("loaded-panel")).toHaveTextContent("恢复成功");
    expect(load).toHaveBeenCalledTimes(2);
  });
});

describe("LazyDeferredDialog", () => {
  it("does not mount a placeholder role=dialog during load and recovers on chunk error", async () => {
    const user = userEvent.setup();
    let rejectFirst!: (err: Error) => void;
    let attempt = 0;
    const load = vi.fn(() => {
      attempt += 1;
      if (attempt === 1) {
        return new Promise<{ default: ComponentType<PanelProps> }>((_, reject) => {
          rejectFirst = reject;
        });
      }
      return Promise.resolve({ default: SampleDialog });
    });

    const onClose = vi.fn();
    render(
      <LazyDeferredDialog load={load} componentProps={{ label: "真实对话框" }} onClose={onClose} />,
    );

    expect(screen.queryByRole("dialog")).toBeNull();
    rejectFirst(new TypeError("chunk fetch failed"));

    const errorDialog = await screen.findByRole("dialog", { name: /加载失败|Failed/ });
    expect(within(errorDialog).getByRole("alert")).toBeVisible();

    await user.click(within(errorDialog).getByRole("button", { name: /重试|Retry/ }));
    expect(await screen.findByRole("dialog", { name: "真实对话框" })).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);
  });
});

describe("lazy modal and drawer thin shells", () => {
  it("mounts GatewaySettingsDrawer lazily only when open", async () => {
    const getTenant = vi.spyOn(api.tenants, "get").mockResolvedValue({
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
      created_at: "2026-10-25T08:00:00Z",
    } as never);

    const view = renderWithQueryClient(
      <GatewaySettingsDrawer tenant="acme" open={false} onOpenChange={vi.fn()} />,
    );
    expect(getTenant).not.toHaveBeenCalled();

    view.rerender(<GatewaySettingsDrawer tenant="acme" open onOpenChange={vi.fn()} />);
    expect(
      await screen.findByRole("heading", { name: i18n.t("modelGateway:gatewaySettings.title") }),
    ).toBeVisible();
    expect(getTenant).toHaveBeenCalledTimes(1);
  });

  it("mounts PluginsDrawerButton body lazily when opened", async () => {
    const user = userEvent.setup();
    const listPlugins = vi
      .spyOn(api.modelGatewayPlugins, "list")
      .mockResolvedValue({ items: [] } as never);

    renderWithQueryClient(<PluginsDrawerButton tenant="acme" />);
    expect(listPlugins).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: i18n.t("nav:items.modelGatewayPlugins") }));
    expect(
      await screen.findByRole("heading", { name: i18n.t("nav:items.modelGatewayPlugins") }),
    ).toBeVisible();
  });

  it("mounts MarketplaceInstallDialog lazily when rendered", async () => {
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });

    renderWithQueryClient(
      <MarketplaceInstallDialog
        tenant="acme"
        item={{
          id: "skill:acme/review",
          kind: "skill",
          suggested_name: "review",
          title: "Acme Review",
          description: "Automated review",
          installed: false,
        }}
        onClose={vi.fn()}
      />,
    );

    expect(
      await screen.findByRole("heading", {
        name: i18n.t("capabilities:marketplace.dialog.title", { name: "Acme Review" }),
      }),
    ).toBeVisible();
  });
});
