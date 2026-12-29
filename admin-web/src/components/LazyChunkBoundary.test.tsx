import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ComponentType, createElement, forwardRef, lazy, memo, Suspense } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import {
  clearLazyChunkCacheForTest,
  LazyChunkBoundary,
  type LazyChunkLoader,
  setLazyChunkInterceptorForTest,
} from "~/components/LazyChunkBoundary";

type SampleProps = { label: string };

function SampleSection({ label }: SampleProps) {
  return <div data-testid="loaded-section">{label}</div>;
}

const MemoSection = memo(SampleSection);
const CustomCompareMemoSection = memo(SampleSection, (a, b) => a.label === b.label);
const LazyNestedSection = lazy(() => Promise.resolve({ default: SampleSection }));
const ForwardRefSection = forwardRef<HTMLDivElement, SampleProps>(function ForwardRefSection(
  { label },
  ref,
) {
  return (
    <div ref={ref} data-testid="forward-ref-section">
      {label}
    </div>
  );
});

afterEach(() => {
  setLazyChunkInterceptorForTest(null);
  clearLazyChunkCacheForTest();
  vi.restoreAllMocks();
});

describe("LazyChunkBoundary", () => {
  it("renders fallback while loading, renders loaded component, and caches subsequent mounts", async () => {
    let resolveChunk!: (mod: { default: ComponentType<SampleProps> }) => void;
    const load = vi.fn(
      () =>
        new Promise<{ default: ComponentType<SampleProps> }>((resolve) => {
          resolveChunk = resolve;
        }),
    );

    const view = render(
      <LazyChunkBoundary
        load={load}
        componentProps={{ label: "Ready section" }}
        fallback={<div data-testid="loading-fallback">Loading...</div>}
      />,
    );

    expect(screen.getByTestId("loading-fallback")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(1);

    resolveChunk({ default: SampleSection });
    expect(await screen.findByText("Ready section")).toBeVisible();

    view.unmount();

    render(
      <LazyChunkBoundary
        load={load}
        componentProps={{ label: "Cached section" }}
        fallback={<div data-testid="loading-fallback">Loading...</div>}
      />,
    );
    expect(screen.getByText("Cached section")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(1);
  });

  it("deduplicates concurrent LazyChunkBoundary instances sharing the same load function", async () => {
    let resolveChunk!: (mod: { default: ComponentType<SampleProps> }) => void;
    const load = vi.fn(
      () =>
        new Promise<{ default: ComponentType<SampleProps> }>((resolve) => {
          resolveChunk = resolve;
        }),
    );

    render(
      <div>
        <LazyChunkBoundary
          load={load}
          componentProps={{ label: "Instance A" }}
          fallback={<div data-testid="loading-a" />}
        />
        <LazyChunkBoundary
          load={load}
          componentProps={{ label: "Instance B" }}
          fallback={<div data-testid="loading-b" />}
        />
      </div>,
    );

    expect(screen.getByTestId("loading-a")).toBeVisible();
    expect(screen.getByTestId("loading-b")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(1);

    resolveChunk({ default: SampleSection });
    expect(await screen.findByText("Instance A")).toBeVisible();
    expect(await screen.findByText("Instance B")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(1);
  });

  it("recovers all concurrent boundaries when one retries after a shared failure", async () => {
    const user = userEvent.setup();
    let attempt = 0;
    const load = vi.fn(async () => {
      attempt += 1;
      if (attempt === 1) {
        throw new Error("Shared failure");
      }
      return { default: SampleSection };
    });

    render(
      <div>
        <LazyChunkBoundary load={load} componentProps={{ label: "Peer A" }} fallback={<div />} />
        <LazyChunkBoundary load={load} componentProps={{ label: "Peer B" }} fallback={<div />} />
      </div>,
    );

    const retryButtons = await screen.findAllByRole("button", { name: /重试|Retry/ });
    expect(retryButtons).toHaveLength(2);
    expect(load).toHaveBeenCalledTimes(1);

    await user.click(retryButtons[0]!);
    expect(await screen.findByText("Peer A")).toBeVisible();
    expect(await screen.findByText("Peer B")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it("deduplicates concurrent boundaries sharing a synchronously throwing loader and recovers on Retry", async () => {
    const user = userEvent.setup();
    let attempt = 0;
    const load = vi.fn(() => {
      attempt += 1;
      if (attempt === 1) {
        throw new Error("Synchronous shared throw");
      }
      return Promise.resolve({ default: SampleSection });
    });

    render(
      <div>
        <LazyChunkBoundary
          load={load}
          componentProps={{ label: "Sync Peer A" }}
          fallback={<div />}
        />
        <LazyChunkBoundary
          load={load}
          componentProps={{ label: "Sync Peer B" }}
          fallback={<div />}
        />
      </div>,
    );

    const retryButtons = await screen.findAllByRole("button", { name: /重试|Retry/ });
    expect(retryButtons).toHaveLength(2);
    expect(load).toHaveBeenCalledTimes(1);

    await user.click(retryButtons[0]!);
    expect(await screen.findByText("Sync Peer A")).toBeVisible();
    expect(await screen.findByText("Sync Peer B")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it("accepts React.memo, custom-compare React.memo, React.forwardRef, and React.lazy valid component exports", async () => {
    const memoLoad: LazyChunkLoader<SampleProps> = vi.fn(() =>
      Promise.resolve({ default: MemoSection }),
    );
    const customMemoLoad: LazyChunkLoader<SampleProps> = vi.fn(() =>
      Promise.resolve({ default: CustomCompareMemoSection }),
    );
    const forwardLoad: LazyChunkLoader<SampleProps> = vi.fn(() =>
      Promise.resolve({ default: ForwardRefSection }),
    );
    const lazyLoad: LazyChunkLoader<SampleProps> = vi.fn(() =>
      Promise.resolve({ default: LazyNestedSection }),
    );

    render(
      <div>
        <LazyChunkBoundary
          load={memoLoad}
          componentProps={{ label: "Memo OK" }}
          fallback={<div />}
        />
        <LazyChunkBoundary
          load={customMemoLoad}
          componentProps={{ label: "Custom Memo OK" }}
          fallback={<div />}
        />
        <LazyChunkBoundary
          load={forwardLoad}
          componentProps={{ label: "ForwardRef OK" }}
          fallback={<div />}
        />
        <Suspense fallback={<div />}>
          <LazyChunkBoundary
            load={lazyLoad}
            componentProps={{ label: "Lazy OK" }}
            fallback={<div />}
          />
        </Suspense>
      </div>,
    );

    expect(await screen.findByText("Memo OK")).toBeVisible();
    expect(await screen.findByText("Custom Memo OK")).toBeVisible();
    expect(await screen.findByText("ForwardRef OK")).toBeVisible();
    expect(await screen.findByText("Lazy OK")).toBeVisible();
  });

  it.each([
    ["plain object default", { default: {} }],
    ["number default", { default: 123 }],
    ["string default", { default: "div" }],
    ["null default", { default: null }],
    ["undefined default", { default: undefined }],
    ["null module", null],
    ["undefined module", undefined],
    ["React element default", { default: createElement("div") }],
    ["legacy react.element $$typeof", { default: { $$typeof: Symbol.for("react.element") } }],
    [
      "react.transitional.element $$typeof",
      { default: { $$typeof: Symbol.for("react.transitional.element") } },
    ],
    ["fake string $$typeof", { default: { $$typeof: "fake" } }],
    [
      "invalid memo wrapper with object type",
      { default: { $$typeof: Symbol.for("react.memo"), type: {} } },
    ],
    [
      "invalid memo wrapper missing compare",
      { default: { $$typeof: Symbol.for("react.memo"), type: (): null => null } },
    ],
    [
      "invalid memo wrapper with undefined compare",
      {
        default: {
          $$typeof: Symbol.for("react.memo"),
          type: (): null => null,
          compare: undefined,
        },
      },
    ],
    [
      "invalid memo wrapper with non-function compare",
      { default: { $$typeof: Symbol.for("react.memo"), type: (): null => null, compare: 123 } },
    ],
    [
      "invalid forwardRef wrapper with null render",
      { default: { $$typeof: Symbol.for("react.forward_ref"), render: null } },
    ],
    ["invalid lazy wrapper without _init", { default: { $$typeof: Symbol.for("react.lazy") } }],
    [
      "invalid lazy wrapper missing _payload",
      { default: { $$typeof: Symbol.for("react.lazy"), _init: (): null => null } },
    ],
    [
      "invalid lazy wrapper with malformed _payload",
      { default: { $$typeof: Symbol.for("react.lazy"), _init: (): null => null, _payload: {} } },
    ],
    [
      "invalid uninitialized lazy wrapper with non-function _result",
      {
        default: {
          $$typeof: Symbol.for("react.lazy"),
          _init: (): null => null,
          _payload: { _status: -1, _result: null },
        },
      },
    ],
    [
      "invalid pending lazy wrapper with non-thenable _result",
      {
        default: {
          $$typeof: Symbol.for("react.lazy"),
          _init: (): null => null,
          _payload: { _status: 0, _result: {} },
        },
      },
    ],
    [
      "invalid resolved lazy wrapper with invalid default export",
      {
        default: {
          $$typeof: Symbol.for("react.lazy"),
          _init: (): null => null,
          _payload: { _status: 1, _result: { default: {} } },
        },
      },
    ],
    [
      "invalid rejected lazy wrapper",
      {
        default: {
          $$typeof: Symbol.for("react.lazy"),
          _init: (): null => null,
          _payload: { _status: 2, _result: new Error("boom") },
        },
      },
    ],
    [
      "invalid lazy wrapper with unknown _status",
      {
        default: {
          $$typeof: Symbol.for("react.lazy"),
          _init: (): null => null,
          _payload: { _status: 99, _result: (): null => null },
        },
      },
    ],
  ])("rejects invalid export (%s) without caching and recovers on retry", async (_name, badMod) => {
    const user = userEvent.setup();
    let attempt = 0;
    const load = vi.fn(() => {
      attempt += 1;
      if (attempt === 1) {
        return Promise.resolve(badMod as unknown as { default: ComponentType<SampleProps> });
      }
      return Promise.resolve({ default: SampleSection });
    });

    render(
      <div>
        <div data-testid="healthy-sibling">Page intact</div>
        <LazyChunkBoundary
          load={load}
          componentProps={{ label: "Valid after retry" }}
          fallback={<div data-testid="loading-fallback" />}
        />
      </div>,
    );

    expect(await screen.findByRole("alert")).toBeVisible();
    expect(screen.getByTestId("healthy-sibling")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(1);

    await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
    expect(await screen.findByText("Valid after retry")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it.each([
    ["null", null],
    ["undefined", undefined],
    ["0", 0],
    ["empty string", ""],
    ["false", false],
  ])(
    "enters error state for falsy rejection (%s) and recovers on Retry and online",
    async (_name, rejection) => {
      const user = userEvent.setup();
      let attempt = 0;
      const retryLoad = vi.fn(() => {
        attempt += 1;
        if (attempt === 1) {
          return Promise.reject(rejection);
        }
        return Promise.resolve({ default: SampleSection });
      });

      const firstView = render(
        <LazyChunkBoundary
          load={retryLoad}
          componentProps={{ label: "Retry recovered" }}
          fallback={<div data-testid="loading-fallback" />}
        />,
      );

      expect(await screen.findByRole("alert")).toBeVisible();
      await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
      expect(await screen.findByText("Retry recovered")).toBeVisible();
      expect(retryLoad).toHaveBeenCalledTimes(2);
      firstView.unmount();

      let onlineAttempt = 0;
      const onlineLoad = vi.fn(() => {
        onlineAttempt += 1;
        if (onlineAttempt === 1) {
          return Promise.reject(rejection);
        }
        return Promise.resolve({ default: SampleSection });
      });

      render(
        <LazyChunkBoundary
          load={onlineLoad}
          componentProps={{ label: "Online recovered" }}
          fallback={<div data-testid="loading-fallback" />}
        />,
      );

      expect(await screen.findByRole("alert")).toBeVisible();
      act(() => {
        window.dispatchEvent(new Event("online"));
      });
      expect(await screen.findByText("Online recovered")).toBeVisible();
      expect(onlineLoad).toHaveBeenCalledTimes(2);
    },
  );

  it("catches synchronous throws without crashing siblings and recovers on Retry", async () => {
    const user = userEvent.setup();
    let attempt = 0;
    const load = vi.fn(() => {
      attempt += 1;
      if (attempt === 1) {
        throw new Error("Sync chunk throw");
      }
      return Promise.resolve({ default: SampleSection });
    });

    render(
      <div>
        <div data-testid="sync-sibling">Sibling alive</div>
        <LazyChunkBoundary
          load={load}
          componentProps={{ label: "Recovered after sync throw" }}
          fallback={<div data-testid="loading-fallback" />}
        />
      </div>,
    );

    expect(await screen.findByRole("alert")).toBeVisible();
    expect(screen.getByTestId("sync-sibling")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(1);

    await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
    expect(await screen.findByText("Recovered after sync throw")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it("ignores late resolution after unmount without throwing", async () => {
    let resolveChunk!: (mod: { default: ComponentType<SampleProps> }) => void;
    const load = vi.fn(
      () =>
        new Promise<{ default: ComponentType<SampleProps> }>((resolve) => {
          resolveChunk = resolve;
        }),
    );

    const view = render(
      <LazyChunkBoundary
        load={load}
        componentProps={{ label: "Unmounted" }}
        fallback={<div data-testid="loading-fallback" />}
      />,
    );
    view.unmount();

    await act(async () => {
      resolveChunk({ default: SampleSection });
      await Promise.resolve();
    });
    expect(load).toHaveBeenCalledTimes(1);
  });
});
