export const MAX_SCROLL_HISTORY_ENTRIES = 50;

export type ScrollPosition = {
  scrollX: number;
  scrollY: number;
};

type ScrollLocationLike = {
  href: string;
  hash?: string;
  state?: { __TSR_key?: string };
};

type ScrollRouterLike = {
  subscribe: {
    (
      eventType: "onBeforeLoad",
      fn: (event: { fromLocation?: ScrollLocationLike; toLocation: ScrollLocationLike }) => void,
    ): () => void;
    (
      eventType: "onRendered",
      fn: (event: { fromLocation?: ScrollLocationLike; toLocation: ScrollLocationLike }) => void,
    ): () => void;
  };
};

export function getScrollLocationKey(location: ScrollLocationLike): string {
  return location.state?.__TSR_key || location.href;
}

export class BoundedScrollHistory {
  readonly #maxEntries: number;
  readonly #entries = new Map<string, ScrollPosition>();

  constructor(maxEntries = MAX_SCROLL_HISTORY_ENTRIES) {
    this.#maxEntries = Math.max(1, maxEntries);
  }

  get size(): number {
    return this.#entries.size;
  }

  set(key: string, position: ScrollPosition): void {
    this.#entries.delete(key);
    this.#entries.set(key, { scrollX: position.scrollX, scrollY: position.scrollY });
    while (this.#entries.size > this.#maxEntries) {
      const oldestKey = this.#entries.keys().next().value;
      if (oldestKey === undefined) break;
      this.#entries.delete(oldestKey);
    }
  }

  get(key: string): ScrollPosition | undefined {
    const entry = this.#entries.get(key);
    if (!entry) return undefined;
    this.#entries.delete(key);
    this.#entries.set(key, entry);
    return entry;
  }

  clear(): void {
    this.#entries.clear();
  }
}

// external: @tanstack/router-core scrollRestoration registers a document capture scroll listener that retains detached DOM nodes in a strong Set.
export function setupWindowScrollRestoration(
  router: ScrollRouterLike,
  options?: { maxEntries?: number },
): { cleanup: () => void; history: BoundedScrollHistory } {
  const scrollHistory = new BoundedScrollHistory(options?.maxEntries);
  if (typeof window === "undefined") {
    return { cleanup: () => scrollHistory.clear(), history: scrollHistory };
  }

  try {
    if ("scrollRestoration" in window.history) {
      window.history.scrollRestoration = "manual";
    }
  } catch {}

  const unsubBeforeLoad = router.subscribe("onBeforeLoad", ({ fromLocation }) => {
    if (!fromLocation) return;
    scrollHistory.set(getScrollLocationKey(fromLocation), {
      scrollX: window.scrollX,
      scrollY: window.scrollY,
    });
  });

  const unsubRendered = router.subscribe("onRendered", ({ toLocation }) => {
    const saved = scrollHistory.get(getScrollLocationKey(toLocation));
    if (saved) {
      window.scrollTo({ left: saved.scrollX, top: saved.scrollY });
    } else if (!toLocation.hash) {
      window.scrollTo({ left: 0, top: 0 });
    }
  });

  return {
    history: scrollHistory,
    cleanup: () => {
      unsubBeforeLoad();
      unsubRendered();
      scrollHistory.clear();
    },
  };
}
