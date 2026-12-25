import { keepPreviousData, QueryClient, QueryObserver } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { useCursorPage } from "~/hooks/useCursorPage";

afterEach(() => sessionStorage.clear());

describe("useCursorPage", () => {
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
});
