import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { advanceSessionEpoch } from "~/features/auth/session";
import {
  type BreakGlassGrant,
  breakGlassKeys,
  useBreakGlassAction,
  useCreateBreakGlassGrant,
} from "~/features/breakGlass/api";

afterEach(() => {
  vi.restoreAllMocks();
});

const GRANT = {
  id: "bg_1",
  kind: "break_glass",
  instance_id: "ins_1",
  project_id: "prj_1",
  owner_id: "usr_owner",
  requester_id: "usr_a",
  reason: "incident",
  status: "pending",
  created_at: "2026-12-12T00:00:00Z",
} as unknown as BreakGlassGrant;

describe("breakGlass mutation cross-account isolation", () => {
  it("does not backfill shared QueryClient cache when createGrant or grant action settles after session epoch change", async () => {
    let resolveCreate!: (g: BreakGlassGrant) => void;
    let createStarted!: () => void;
    const createReady = new Promise<void>((r) => {
      createStarted = r;
    });
    vi.spyOn(api.breakGlass, "createGrant").mockImplementationOnce(
      () =>
        new Promise((r) => {
          resolveCreate = r;
          createStarted();
        }) as ReturnType<typeof api.breakGlass.createGrant>,
    );
    let resolveApprove!: (g: BreakGlassGrant) => void;
    let approveStarted!: () => void;
    const approveReady = new Promise<void>((r) => {
      approveStarted = r;
    });
    vi.spyOn(api.breakGlass, "approveGrant").mockImplementationOnce(
      () =>
        new Promise((r) => {
          resolveApprove = r;
          approveStarted();
        }) as ReturnType<typeof api.breakGlass.approveGrant>,
    );

    const qc = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );

    const createHook = renderHook(() => useCreateBreakGlassGrant("tnt_1", "ins_1"), { wrapper });
    const actionHook = renderHook(() => useBreakGlassAction("tnt_1"), { wrapper });

    let pCreate!: Promise<BreakGlassGrant>;
    let pAction!: Promise<BreakGlassGrant>;
    act(() => {
      pCreate = createHook.result.current.mutateAsync({
        reason: "incident",
        duration_minutes: 30,
      } as never);
      pAction = actionHook.result.current.mutateAsync({ grant: GRANT, action: "approve" });
    });
    await Promise.all([createReady, approveReady]);

    // User A signs out and User B signs in while mutations are still in flight.
    advanceSessionEpoch();
    qc.clear();
    createHook.unmount();
    actionHook.unmount();

    await act(async () => {
      resolveCreate(GRANT);
      resolveApprove({ ...GRANT, status: "active" });
      await Promise.all([pCreate, pAction]);
    });

    expect(qc.getQueryData(breakGlassKeys.detail("tnt_1", GRANT.id))).toBeUndefined();
  });
});
