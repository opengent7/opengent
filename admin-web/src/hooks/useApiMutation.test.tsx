import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { toast } from "~/components/ui/toast";
import { useApiMutation } from "~/hooks/useApiMutation";

afterEach(() => vi.restoreAllMocks());

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

it("toasts errors by default and stays silent when toastError is false", async () => {
  const add = vi.spyOn(toast, "add");
  const fail = () => Promise.reject(new Error("boom"));

  const loud = renderHook(() => useApiMutation({ mutationFn: fail }), { wrapper });
  await act(async () => {
    await loud.result.current.mutateAsync().catch(() => undefined);
  });
  await waitFor(() => expect(add).toHaveBeenCalledWith(expect.objectContaining({ type: "error" })));

  add.mockClear();
  const quiet = renderHook(() => useApiMutation({ mutationFn: fail, toastError: false }), {
    wrapper,
  });
  await act(async () => {
    await quiet.result.current.mutateAsync().catch(() => undefined);
  });
  await waitFor(() => expect(quiet.result.current.error).toBeInstanceOf(Error));
  expect(add).not.toHaveBeenCalled();
});
