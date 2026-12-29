import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ComponentType, createElement, forwardRef, lazy, memo } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  LazyDeferredDialog,
  LazyPanelBoundary,
  type LazyPanelLoader,
} from "~/components/LazyPanelBoundary";
import { MarketplaceInstallDialog } from "~/features/capabilities/components/MarketplaceInstallDialog";
import { GatewaySettingsDrawer } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { PluginsDrawerButton } from "~/features/model-gateway/components/PluginsDrawer";
import * as i18nMod from "~/i18n";
import { i18n, loadLocale } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
  useMatch: () => undefined,
}));

type PanelProps = { label: string };
type BoundaryKind = "panel" | "dialog";

const REACT_MEMO_TYPE = Symbol.for("react.memo");
const REACT_FORWARD_REF_TYPE = Symbol.for("react.forward_ref");
const REACT_LAZY_TYPE = Symbol.for("react.lazy");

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

function componentFor(kind: BoundaryKind): ComponentType<PanelProps> {
  return kind === "panel" ? SamplePanel : SampleDialog;
}

function renderBoundary(
  kind: BoundaryKind,
  props: {
    load: LazyPanelLoader<PanelProps>;
    label: string;
    namespaces?: readonly i18nMod.Namespace[];
    onClose?: () => void;
  },
) {
  if (kind === "panel") {
    return render(
      <LazyPanelBoundary
        load={props.load}
        namespaces={props.namespaces}
        componentProps={{ label: props.label }}
        fallback={<div data-testid="panel-skeleton">loading</div>}
      />,
    );
  }
  return render(
    <LazyDeferredDialog
      load={props.load}
      namespaces={props.namespaces}
      componentProps={{ label: props.label }}
      onClose={props.onClose ?? vi.fn()}
    />,
  );
}

function makeCircularMemo(): Record<string, unknown> {
  const obj: Record<string, unknown> = {
    $$typeof: REACT_MEMO_TYPE,
    compare: null,
  };
  obj.type = obj;
  return obj;
}

const INVALID_EXPORTS: ReadonlyArray<[string, unknown]> = [
  ["module is null", null],
  ["module is undefined", undefined],
  ["default is null", { default: null }],
  ["default is undefined", { default: undefined }],
  ["default is empty object", { default: {} }],
  ["default is number", { default: 123 }],
  ["default is string", { default: "div" }],
  ["default is JSX element", { default: createElement("div") }],
  ["default has fake $$typeof", { default: { $$typeof: "fake" } }],
  ["memo missing compare", { default: { $$typeof: REACT_MEMO_TYPE, type: SamplePanel } }],
  [
    "memo undefined compare",
    { default: { $$typeof: REACT_MEMO_TYPE, type: SamplePanel, compare: undefined } },
  ],
  [
    "memo non-function compare",
    { default: { $$typeof: REACT_MEMO_TYPE, type: SamplePanel, compare: 123 } },
  ],
  ["memo invalid type", { default: { $$typeof: REACT_MEMO_TYPE, type: {}, compare: null } }],
  ["memo exceeding max depth", { default: makeCircularMemo() }],
  [
    "forwardRef invalid render",
    { default: { $$typeof: REACT_FORWARD_REF_TYPE, render: "not-a-fn" } },
  ],
  ["lazy missing _payload", { default: { $$typeof: REACT_LAZY_TYPE, _init: () => SamplePanel } }],
  [
    "lazy non-function _init",
    {
      default: {
        $$typeof: REACT_LAZY_TYPE,
        _init: null,
        _payload: { _status: -1, _result: () => Promise.resolve({ default: SamplePanel }) },
      },
    },
  ],
  [
    "lazy _status -1 with non-function _result",
    {
      default: {
        $$typeof: REACT_LAZY_TYPE,
        _init: () => SamplePanel,
        _payload: { _status: -1, _result: "not-a-fn" },
      },
    },
  ],
  [
    "lazy _status 0 with non-thenable _result",
    {
      default: {
        $$typeof: REACT_LAZY_TYPE,
        _init: () => SamplePanel,
        _payload: { _status: 0, _result: {} },
      },
    },
  ],
  [
    "lazy _status 1 with invalid default",
    {
      default: {
        $$typeof: REACT_LAZY_TYPE,
        _init: () => SamplePanel,
        _payload: { _status: 1, _result: { default: {} } },
      },
    },
  ],
  [
    "lazy _status 2 rejected",
    {
      default: {
        $$typeof: REACT_LAZY_TYPE,
        _init: () => SamplePanel,
        _payload: { _status: 2, _result: new Error("boom") },
      },
    },
  ],
  [
    "lazy unknown _status",
    {
      default: {
        $$typeof: REACT_LAZY_TYPE,
        _init: () => SamplePanel,
        _payload: { _status: 99, _result: SamplePanel },
      },
    },
  ],
];

const FALSY_REJECTIONS: ReadonlyArray<[string, unknown]> = [
  ["null", null],
  ["undefined", undefined],
  ["0", 0],
  ["empty string", ""],
  ["false", false],
  ["NaN", Number.NaN],
];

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

describe.each<BoundaryKind>(["panel", "dialog"])("concurrent deduplication (%s)", (kind) => {
  it("deduplicates concurrent async loads and recovers both peers on retry", async () => {
    const user = userEvent.setup();
    let rejectFirst!: (err: unknown) => void;
    let attempt = 0;
    const load = vi.fn(() => {
      attempt += 1;
      if (attempt === 1) {
        return new Promise<{ default: ComponentType<PanelProps> }>((_, reject) => {
          rejectFirst = reject;
        });
      }
      return Promise.resolve({ default: componentFor(kind) });
    });

    if (kind === "panel") {
      render(
        <div>
          <LazyPanelBoundary load={load} componentProps={{ label: "Peer A" }} />
          <LazyPanelBoundary load={load} componentProps={{ label: "Peer B" }} />
        </div>,
      );
    } else {
      render(
        <div>
          <LazyDeferredDialog load={load} componentProps={{ label: "Peer A" }} onClose={vi.fn()} />
          <LazyDeferredDialog load={load} componentProps={{ label: "Peer B" }} onClose={vi.fn()} />
        </div>,
      );
    }

    expect(load).toHaveBeenCalledTimes(1);
    rejectFirst(new TypeError("network reset"));

    const retryButtons = await screen.findAllByRole("button", {
      name: /重试|Retry/,
      hidden: kind === "dialog",
    });
    expect(retryButtons).toHaveLength(2);
    expect(load).toHaveBeenCalledTimes(1);

    await user.click(retryButtons[retryButtons.length - 1]!);
    expect(await screen.findByText("Peer A")).toBeVisible();
    expect(await screen.findByText("Peer B")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it("deduplicates concurrent synchronous throws into strictly 1 call and recovers both peers on retry", async () => {
    const user = userEvent.setup();
    let attempt = 0;
    const load = vi.fn(() => {
      attempt += 1;
      if (attempt === 1) {
        throw new Error("synchronous loader failure");
      }
      return Promise.resolve({ default: componentFor(kind) });
    });

    if (kind === "panel") {
      render(
        <div>
          <LazyPanelBoundary load={load} componentProps={{ label: "Sync A" }} />
          <LazyPanelBoundary load={load} componentProps={{ label: "Sync B" }} />
        </div>,
      );
    } else {
      render(
        <div>
          <LazyDeferredDialog load={load} componentProps={{ label: "Sync A" }} onClose={vi.fn()} />
          <LazyDeferredDialog load={load} componentProps={{ label: "Sync B" }} onClose={vi.fn()} />
        </div>,
      );
    }

    expect(load).toHaveBeenCalledTimes(1);
    const retryButtons = await screen.findAllByRole("button", {
      name: /重试|Retry/,
      hidden: kind === "dialog",
    });
    expect(retryButtons).toHaveLength(2);
    expect(load).toHaveBeenCalledTimes(1);

    await user.click(retryButtons[retryButtons.length - 1]!);
    expect(await screen.findByText("Sync A")).toBeVisible();
    expect(await screen.findByText("Sync B")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);
  });
});

describe.each<BoundaryKind>(["panel", "dialog"])(
  "React 19 component export validation (%s)",
  (kind) => {
    it.each(INVALID_EXPORTS)(
      "rejects invalid export (%s) without caching and recovers on retry",
      async (_caseName, badModule) => {
        const user = userEvent.setup();
        let attempt = 0;
        const load = vi.fn(async () => {
          attempt += 1;
          if (attempt === 1) {
            return badModule as { default: ComponentType<PanelProps> };
          }
          return { default: componentFor(kind) };
        });

        renderBoundary(kind, { load, label: "Recovered" });

        expect(await screen.findByRole("alert")).toBeVisible();
        expect(load).toHaveBeenCalledTimes(1);

        await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
        expect(await screen.findByText("Recovered")).toBeVisible();
        expect(load).toHaveBeenCalledTimes(2);
      },
    );

    it.each<
      readonly [
        string,
        () =>
          | ComponentType<PanelProps>
          | { comp: ComponentType<PanelProps>; afterLoad?: () => void },
      ]
    >([
      ["function component", () => componentFor(kind)],
      ["React.memo(Comp)", () => memo(componentFor(kind))],
      [
        "React.memo(Comp, customCompare)",
        () => memo(componentFor(kind), (prev, next) => prev.label === next.label),
      ],
      [
        "React.forwardRef",
        () =>
          forwardRef<HTMLDivElement, PanelProps>(function ForwardedComp({ label }, ref) {
            return kind === "panel" ? (
              <div ref={ref} data-testid="loaded-panel">
                {label}
              </div>
            ) : (
              <div ref={ref} role="dialog" aria-label={label}>
                <span>{label}</span>
              </div>
            );
          }),
      ],
      [
        "React.memo(React.forwardRef(...))",
        () =>
          memo(
            forwardRef<HTMLDivElement, PanelProps>(function MemoForwardedComp({ label }, ref) {
              return kind === "panel" ? (
                <div ref={ref} data-testid="loaded-panel">
                  {label}
                </div>
              ) : (
                <div ref={ref} role="dialog" aria-label={label}>
                  <span>{label}</span>
                </div>
              );
            }),
          ),
      ],
      [
        "React.lazy (status -1 -> 1)",
        () => ({ comp: lazy(() => Promise.resolve({ default: componentFor(kind) })) }),
      ],
      [
        "React.lazy (status 0 pending thenable)",
        () => {
          let resolveInner!: (mod: { default: ComponentType<PanelProps> }) => void;
          const inner = lazy(
            () =>
              new Promise<{ default: ComponentType<PanelProps> }>((resolve) => {
                resolveInner = resolve;
              }),
          ) as unknown as {
            _init: (p: unknown) => ComponentType<PanelProps>;
            _payload: { _status: number; _result: unknown };
          };
          let thrown: unknown;
          try {
            inner._init(inner._payload);
          } catch (err) {
            thrown = err;
          }
          expect(thrown).toBeInstanceOf(Promise);
          expect(inner._payload._status).toBe(0);
          return {
            comp: inner as unknown as ComponentType<PanelProps>,
            afterLoad: () => resolveInner({ default: componentFor(kind) }),
          };
        },
      ],
      [
        "React.lazy (status 1 resolved valid default)",
        () => {
          const inner = lazy(() => Promise.resolve({ default: componentFor(kind) })) as unknown as {
            _init: (p: unknown) => ComponentType<PanelProps>;
            _payload: { _status: number; _result: unknown };
          };
          inner._payload = { _status: 1, _result: { default: componentFor(kind) } };
          return { comp: inner as unknown as ComponentType<PanelProps> };
        },
      ],
    ])("accepts and renders valid export (%s)", async (_caseName, buildComp) => {
      const built = buildComp();
      const comp = typeof built === "object" && "comp" in built ? built.comp : built;
      const afterLoad = typeof built === "object" && "comp" in built ? built.afterLoad : undefined;
      const load = vi.fn(async () => ({ default: comp }));
      renderBoundary(kind, { load, label: "Valid Export" });

      if (afterLoad) {
        await waitFor(() => expect(load).toHaveBeenCalledTimes(1));
        afterLoad();
      }
      expect(await screen.findByText("Valid Export")).toBeVisible();
      expect(load).toHaveBeenCalledTimes(1);
    });
  },
);

describe.each<BoundaryKind>(["panel", "dialog"])(
  "falsy rejections without retry loops (%s)",
  (kind) => {
    it.each(FALSY_REJECTIONS)(
      "handles chunk load() rejecting with %s and recovers on retry",
      async (_name, falsyReason) => {
        const user = userEvent.setup();
        let attempt = 0;
        const load = vi.fn(() => {
          attempt += 1;
          if (attempt === 1) {
            return Promise.reject(falsyReason);
          }
          return Promise.resolve({ default: componentFor(kind) });
        });

        renderBoundary(kind, { load, label: "Chunk Retry OK" });

        expect(await screen.findByRole("alert")).toBeVisible();
        await waitFor(() => expect(load).toHaveBeenCalledTimes(1));

        await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
        expect(await screen.findByText("Chunk Retry OK")).toBeVisible();
        expect(load).toHaveBeenCalledTimes(2);
      },
    );

    it.each(FALSY_REJECTIONS)(
      "handles ensureNamespaces() rejecting with %s and recovers on retry",
      async (_name, falsyReason) => {
        const user = userEvent.setup();
        i18n.removeResourceBundle("zh-CN", "visibilitySwitches");
        const nsSpy = vi
          .spyOn(i18nMod, "ensureNamespaces")
          .mockRejectedValueOnce(falsyReason)
          .mockResolvedValueOnce(undefined);
        const load = vi.fn(async () => ({ default: componentFor(kind) }));

        renderBoundary(kind, {
          load,
          namespaces: ["visibilitySwitches"],
          label: "Namespace Retry OK",
        });

        expect(await screen.findByRole("alert")).toBeVisible();
        await waitFor(() => expect(nsSpy).toHaveBeenCalledTimes(1));

        await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
        expect(await screen.findByText("Namespace Retry OK")).toBeVisible();
        expect(nsSpy).toHaveBeenCalledTimes(2);
      },
    );
  },
);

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
