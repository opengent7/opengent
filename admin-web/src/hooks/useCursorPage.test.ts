import { keepPreviousData, QueryClient, QueryObserver } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { prevOf, rememberPrev, useCursorPage } from "~/hooks/useCursorPage";

afterEach(() => sessionStorage.clear());

describe("useCursorPage", () => {
  it("goes forward and back across pages", () => {
    const setCursor = vi.fn();
    useCursorPage(undefined, setCursor, "p2").onNext();
    expect(setCursor).toHaveBeenLastCalledWith("p2");
    useCursorPage("p2", setCursor, "p3").onNext();
    expect(setCursor).toHaveBeenLastCalledWith("p3");

    useCursorPage("p3", setCursor, undefined).onPrev();
    expect(setCursor).toHaveBeenLastCalledWith("p2");
    useCursorPage("p2", setCursor, "p3").onPrev();
    expect(setCursor).toHaveBeenLastCalledWith(undefined);
  });

  it("keeps the previous page after a reload because it is stored per token", () => {
    rememberPrev("p3", "p2");
    expect(prevOf("p3")).toBe("p2");
  });

  it("falls back to the first page for a shared link without history", () => {
    const setCursor = vi.fn();
    const page = useCursorPage("unknown", setCursor, undefined);
    expect(page.hasPrev).toBe(true);
    page.onPrev();
    expect(setCursor).toHaveBeenLastCalledWith(undefined);
  });

  it("preserves previous-page link when next is clicked repeatedly while keepPreviousData holds the prior token", async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    let releaseSecondPage!: () => void;
    const secondPageGate = new Promise<void>((resolve) => {
      releaseSecondPage = resolve;
    });
    const fetchPage = async (pageToken: string | undefined) => {
      if (pageToken === undefined) {
        return { items: ["m1"], next_page_token: "p2" };
      }
      await secondPageGate;
      return { items: ["m2"], next_page_token: undefined };
    };
    const optionsFor = (pageToken: string | undefined) => ({
      queryKey: ["members", pageToken] as const,
      queryFn: () => fetchPage(pageToken),
      placeholderData: keepPreviousData,
    });

    let cursor: string | undefined;
    const setCursor = (next: string | undefined) => {
      cursor = next;
    };
    const observer = new QueryObserver(queryClient, optionsFor(cursor));
    const unsubscribe = observer.subscribe(() => {});

    await queryClient.ensureQueryData(optionsFor(undefined));
    observer.setOptions(optionsFor(cursor));
    let state = observer.getCurrentResult();

    useCursorPage(cursor, setCursor, state.data?.next_page_token, state.isPlaceholderData).onNext();
    expect(cursor).toBe("p2");

    observer.setOptions(optionsFor(cursor));
    state = observer.getCurrentResult();
    expect(state.isPlaceholderData).toBe(true);
    expect(state.data?.next_page_token).toBe("p2");

    const loadingPage = useCursorPage(
      cursor,
      setCursor,
      state.data?.next_page_token,
      state.isPlaceholderData,
    );
    expect(loadingPage.hasNext).toBe(false);
    loadingPage.onNext();
    useCursorPage(cursor, setCursor, state.data?.next_page_token).onNext();

    releaseSecondPage();
    await vi.waitFor(() => {
      expect(observer.getCurrentResult().isPlaceholderData).toBe(false);
    });
    state = observer.getCurrentResult();

    useCursorPage(cursor, setCursor, state.data?.next_page_token, state.isPlaceholderData).onPrev();
    expect(cursor).toBeUndefined();

    unsubscribe();
    queryClient.clear();
  });

  it("isolates previous-page links across different filter views that land on the same boundary token", () => {
    const setCursor = vi.fn();

    window.history.replaceState(null, "", "/acme/instances");
    useCursorPage(undefined, setCursor, "tok50").onNext();
    window.history.replaceState(null, "", "/acme/instances?cursor=tok50");
    useCursorPage("tok50", setCursor, "tok100").onNext();
    expect(setCursor).toHaveBeenLastCalledWith("tok100");

    window.history.replaceState(null, "", "/acme/instances?state=running");
    useCursorPage(undefined, setCursor, "tok100").onNext();
    window.history.replaceState(null, "", "/acme/instances?state=running&cursor=tok100");
    useCursorPage("tok100", setCursor, undefined).onPrev();
    expect(setCursor).toHaveBeenLastCalledWith(undefined);

    window.history.replaceState(null, "", "/acme/instances?cursor=tok100");
    useCursorPage("tok100", setCursor, undefined).onPrev();
    expect(setCursor).toHaveBeenLastCalledWith("tok50");

    useCursorPage(undefined, setCursor, "tok50", false, { tenant: "acme" }).onNext();
    useCursorPage("tok50", setCursor, "tok100", false, { tenant: "acme" }).onNext();
    useCursorPage(undefined, setCursor, "tok100", false, {
      tenant: "acme",
      state: "running",
    }).onNext();
    useCursorPage("tok100", setCursor, undefined, false, { tenant: "acme" }).onPrev();
    expect(setCursor).toHaveBeenLastCalledWith("tok50");

    window.history.replaceState(null, "", "/");
  });
});
