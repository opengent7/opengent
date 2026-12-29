import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentType } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import {
  clearLazyChunkCacheForTest,
  LazyChunkBoundary,
  setLazyChunkInterceptorForTest,
} from "~/components/LazyChunkBoundary";

type SampleProps = { label: string };

function SampleSection({ label }: SampleProps) {
  return <div data-testid="loaded-section">{label}</div>;
}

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

  it("isolates rejected chunk loads without crashing siblings and recovers on Retry click", async () => {
    const user = userEvent.setup();
    let attempt = 0;
    const load = vi.fn(async () => {
      attempt += 1;
      if (attempt === 1) {
        throw new TypeError("Failed to fetch dynamically imported module");
      }
      return { default: SampleSection };
    });

    render(
      <div>
        <div data-testid="healthy-sibling">Page intact</div>
        <LazyChunkBoundary
          load={load}
          componentProps={{ label: "Recovered via retry" }}
          fallback={<div data-testid="loading-fallback" />}
        />
      </div>,
    );

    expect(await screen.findByRole("alert")).toBeVisible();
    expect(screen.getByTestId("healthy-sibling")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(1);

    await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
    expect(await screen.findByText("Recovered via retry")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it("automatically retries failed chunk load when browser fires online event", async () => {
    let attempt = 0;
    const load = vi.fn(async () => {
      attempt += 1;
      if (attempt === 1) {
        throw new Error("Network offline");
      }
      return { default: SampleSection };
    });

    render(
      <LazyChunkBoundary
        load={load}
        componentProps={{ label: "Recovered online" }}
        fallback={<div data-testid="loading-fallback" />}
      />,
    );

    expect(await screen.findByRole("alert")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(1);

    act(() => {
      window.dispatchEvent(new Event("online"));
    });

    expect(await screen.findByText("Recovered online")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it("catches synchronous throws and malformed modules without default export and recovers cleanly", async () => {
    const user = userEvent.setup();
    let attempt = 0;
    const load = vi.fn(() => {
      attempt += 1;
      if (attempt === 1) {
        throw new Error("Sync chunk throw");
      }
      if (attempt === 2) {
        return Promise.resolve({} as { default: ComponentType<SampleProps> });
      }
      return Promise.resolve({ default: SampleSection });
    });

    render(
      <LazyChunkBoundary
        load={load}
        componentProps={{ label: "Recovered after malformed" }}
        fallback={<div data-testid="loading-fallback" />}
      />,
    );

    expect(await screen.findByRole("alert")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(1);

    await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
    expect(await screen.findByRole("alert")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);

    await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
    expect(await screen.findByText("Recovered after malformed")).toBeVisible();
    expect(load).toHaveBeenCalledTimes(3);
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
