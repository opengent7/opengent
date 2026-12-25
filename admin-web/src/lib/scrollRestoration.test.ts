import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import {
  BoundedScrollHistory,
  MAX_SCROLL_HISTORY_ENTRIES,
  setupWindowScrollRestoration,
} from "~/lib/scrollRestoration";

type Listener = (event: {
  fromLocation?: { href: string; hash?: string; state?: { __TSR_key?: string } };
  toLocation: { href: string; hash?: string; state?: { __TSR_key?: string } };
}) => void;

function createMockRouter() {
  const listeners = new Map<string, Set<Listener>>();
  return {
    subscribe(eventType: "onBeforeLoad" | "onRendered", fn: Listener) {
      let set = listeners.get(eventType);
      if (!set) {
        set = new Set();
        listeners.set(eventType, set);
      }
      set.add(fn);
      return () => {
        set?.delete(fn);
      };
    },
    emit(
      eventType: "onBeforeLoad" | "onRendered",
      event: {
        fromLocation?: { href: string; hash?: string; state?: { __TSR_key?: string } };
        toLocation: { href: string; hash?: string; state?: { __TSR_key?: string } };
      },
    ) {
      for (const fn of listeners.get(eventType) ?? []) fn(event);
    },
  };
}

describe("BoundedScrollHistory", () => {
  it("caps entries at MAX_SCROLL_HISTORY_ENTRIES with LRU eviction", () => {
    const history = new BoundedScrollHistory(3);
    history.set("k1", { scrollX: 0, scrollY: 100 });
    history.set("k2", { scrollX: 0, scrollY: 200 });
    history.set("k3", { scrollX: 0, scrollY: 300 });
    expect(history.get("k1")).toEqual({ scrollX: 0, scrollY: 100 });

    history.set("k4", { scrollX: 0, scrollY: 400 });
    expect(history.size).toBe(3);
    expect(history.get("k2")).toBeUndefined();
    expect(history.get("k1")).toEqual({ scrollX: 0, scrollY: 100 });
    expect(history.get("k3")).toEqual({ scrollX: 0, scrollY: 300 });
    expect(history.get("k4")).toEqual({ scrollX: 0, scrollY: 400 });
  });

  it("defaults to 50 entries", () => {
    const history = new BoundedScrollHistory();
    for (let i = 0; i < MAX_SCROLL_HISTORY_ENTRIES + 20; i += 1) {
      history.set(`k${i}`, { scrollX: 0, scrollY: i * 10 });
    }
    expect(history.size).toBe(MAX_SCROLL_HISTORY_ENTRIES);
    expect(history.get("k0")).toBeUndefined();
    expect(history.get(`k${MAX_SCROLL_HISTORY_ENTRIES + 19}`)).toEqual({
      scrollX: 0,
      scrollY: (MAX_SCROLL_HISTORY_ENTRIES + 19) * 10,
    });
  });
});

describe("setupWindowScrollRestoration", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("saves and restores window scroll positions without attaching a document scroll listener", () => {
    const docAddSpy = vi.spyOn(document, "addEventListener");
    const scrollToSpy = vi.spyOn(window, "scrollTo").mockImplementation(() => undefined);
    let currentX = 0;
    let currentY = 0;
    vi.spyOn(window, "scrollX", "get").mockImplementation(() => currentX);
    vi.spyOn(window, "scrollY", "get").mockImplementation(() => currentY);

    const router = createMockRouter();
    const { cleanup, history } = setupWindowScrollRestoration(router, { maxEntries: 5 });

    expect(docAddSpy).not.toHaveBeenCalledWith("scroll", expect.anything(), expect.anything());
    expect(docAddSpy).not.toHaveBeenCalledWith("scroll", expect.anything());

    const locA = { href: "/admin/t/acme/instances", state: { __TSR_key: "key_a" } };
    const locB = { href: "/admin/t/acme/audit", state: { __TSR_key: "key_b" } };
    const locHash = {
      href: "/admin/platform/settings#security",
      hash: "security",
      state: { __TSR_key: "key_hash" },
    };

    currentX = 12;
    currentY = 640;
    router.emit("onBeforeLoad", { fromLocation: locA, toLocation: locB });
    router.emit("onRendered", { fromLocation: locA, toLocation: locB });
    expect(scrollToSpy).toHaveBeenLastCalledWith({ left: 0, top: 0 });
    expect(history.size).toBe(1);

    scrollToSpy.mockClear();
    currentX = 0;
    currentY = 120;
    router.emit("onBeforeLoad", { fromLocation: locB, toLocation: locHash });
    router.emit("onRendered", { fromLocation: locB, toLocation: locHash });
    expect(scrollToSpy).not.toHaveBeenCalled();

    router.emit("onBeforeLoad", { fromLocation: locHash, toLocation: locA });
    router.emit("onRendered", { fromLocation: locHash, toLocation: locA });
    expect(scrollToSpy).toHaveBeenLastCalledWith({ left: 12, top: 640 });

    cleanup();
    expect(history.size).toBe(0);
  });
});
