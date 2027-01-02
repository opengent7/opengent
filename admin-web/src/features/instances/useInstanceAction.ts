import { OpenGentApiError, OpenGentOperationError } from "@opengent/sdk";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage, errorRequestId } from "~/api/errors";
import { retryAfterMs } from "~/api/queryClient";
import { toast } from "~/components/ui/toast";
import { getSessionEpoch } from "~/features/auth/session";
import { dashboardKeys } from "~/features/dashboard/api";
import type { InstanceAction } from "~/features/instances/actions";
import { instanceKeys, instanceSummaryFilters } from "~/features/instances/api";
import { describeFailure, failureText } from "~/features/instances/failure";
import { setAbortOperationPollersHandler } from "~/features/instances/operationPollers";
import { operationKeys } from "~/features/operations/api";

type Target = { id: string; name: string };
export type RunOptions = {
  runtimeVersionId?: string;
  customImageId?: string | null;
  hours?: number;
  snapshotId?: string;
  targetId?: string;
  reason?: string;
  ownerId?: string;
  confirmSnapshotFallback?: boolean;
};

export const SNAPSHOT_FALLBACK_NOT_CONFIRMED = "SNAPSHOT_FALLBACK_NOT_CONFIRMED";
export const BULK_ACTION_CONCURRENCY = 6;
export const BULK_POLL_BATCH_SIZE = 6;
export const MAX_CONSECUTIVE_POLL_ERRORS = 3;

const OPERATION_POLL_TIMEOUT_MS = 10 * 60_000;
const POLL_BACKOFF_STEPS_MS = [1_500, 3_000, 5_000] as const;
const POLL_JITTER = 0.2;

export function isTransientPollError(error: unknown): boolean {
  if (error instanceof OpenGentOperationError) return false;
  if (
    (error instanceof DOMException ||
      error instanceof Error ||
      Object.prototype.toString.call(error) === "[object DOMException]") &&
    (error as { name?: unknown }).name === "AbortError"
  ) {
    return false;
  }
  if (error instanceof OpenGentApiError) {
    if (error.status >= 400 && error.status < 500) {
      return error.status === 408 || error.status === 429;
    }
    return error.status >= 500;
  }
  return true;
}

const activeOperationPollers = new Set<AbortController>();

export function abortActiveOperationPollers(): void {
  for (const ac of activeOperationPollers) {
    ac.abort();
  }
  activeOperationPollers.clear();
}

setAbortOperationPollersHandler(abortActiveOperationPollers);

function isPageHidden(): boolean {
  return typeof document !== "undefined" && document.hidden === true;
}

function isOffline(): boolean {
  return typeof navigator !== "undefined" && navigator.onLine === false;
}

function abortError(signal: AbortSignal): unknown {
  return signal.reason ?? new DOMException("Aborted", "AbortError");
}

function waitUntilActive(signal: AbortSignal): Promise<void> {
  if (signal.aborted) return Promise.reject(abortError(signal));
  if (!isPageHidden() && !isOffline()) return Promise.resolve();
  return new Promise<void>((resolve, reject) => {
    const cleanup = () => {
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onChange);
      }
      if (typeof window !== "undefined") {
        window.removeEventListener("online", onChange);
      }
      signal.removeEventListener("abort", onAbort);
    };
    const onAbort = () => {
      cleanup();
      reject(abortError(signal));
    };
    const onChange = () => {
      if (!isPageHidden() && !isOffline()) {
        cleanup();
        resolve();
      }
    };
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onChange);
    }
    if (typeof window !== "undefined") {
      window.addEventListener("online", onChange);
    }
    signal.addEventListener("abort", onAbort, { once: true });
  });
}

function sleepVisibilityAware(ms: number, signal: AbortSignal): Promise<void> {
  if (signal.aborted) return Promise.reject(abortError(signal));
  if (ms <= 0) return waitUntilActive(signal);
  return new Promise<void>((resolve, reject) => {
    const targetTime = Date.now() + ms;
    let remaining = ms;
    let startedAt = 0;
    let timerId: ReturnType<typeof setTimeout> | null = null;

    const clearTimer = () => {
      if (timerId !== null) {
        clearTimeout(timerId);
        timerId = null;
      }
    };

    const cleanup = () => {
      clearTimer();
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onStateChange);
      }
      if (typeof window !== "undefined") {
        window.removeEventListener("online", onStateChange);
        window.removeEventListener("offline", onStateChange);
      }
      signal.removeEventListener("abort", onAbort);
    };

    const onAbort = () => {
      cleanup();
      reject(abortError(signal));
    };

    const schedule = () => {
      if (signal.aborted) {
        onAbort();
        return;
      }
      if (isPageHidden() || isOffline()) {
        if (timerId !== null) {
          clearTimer();
          remaining = Math.max(0, remaining - (Date.now() - startedAt));
        }
        return;
      }
      const wallRemaining = targetTime - Date.now();
      if (wallRemaining <= 0 || remaining <= 0) {
        cleanup();
        resolve();
        return;
      }
      if (timerId !== null) return;
      const waitMs = Math.min(remaining, wallRemaining);
      startedAt = Date.now();
      timerId = setTimeout(() => {
        timerId = null;
        if (isPageHidden() || isOffline()) {
          remaining = 0;
          return;
        }
        cleanup();
        resolve();
      }, waitMs);
    };

    const onStateChange = () => {
      schedule();
    };

    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onStateChange);
    }
    if (typeof window !== "undefined") {
      window.addEventListener("online", onStateChange);
      window.addEventListener("offline", onStateChange);
    }
    signal.addEventListener("abort", onAbort, { once: true });
    schedule();
  });
}

function nextPollDelayMs(step: number): number {
  const base = POLL_BACKOFF_STEPS_MS[Math.min(step, POLL_BACKOFF_STEPS_MS.length - 1)]!;
  const factor = 1 + (Math.random() * 2 - 1) * POLL_JITTER;
  return Math.round(base * factor);
}

async function pollOperationOnce(
  tenant: string,
  operationId: string,
  signal: AbortSignal,
): Promise<"succeeded" | "pending"> {
  const op = await api.instances.getOperation({
    path: { operation: operationId },
    headers: { "X-OpenGent-Tenant": tenant },
    signal,
  });
  if (op.status === "succeeded") return "succeeded";
  if (op.status === "failed") {
    throw new OpenGentOperationError(
      operationId,
      op.error_code ?? "OPERATION_FAILED",
      op.error_message || `operation ${operationId} failed`,
    );
  }
  return "pending";
}

async function waitForOperationVisibilityAware(
  tenant: string,
  operationId: string,
  signal: AbortSignal,
): Promise<void> {
  const deadline = Date.now() + OPERATION_POLL_TIMEOUT_MS;
  let step = 0;
  let consecutiveErrors = 0;
  for (;;) {
    await waitUntilActive(signal);
    let status: "succeeded" | "pending";
    try {
      status = await pollOperationOnce(tenant, operationId, signal);
    } catch (err) {
      if (signal.aborted || !isTransientPollError(err)) {
        throw err;
      }
      consecutiveErrors += 1;
      if (consecutiveErrors > MAX_CONSECUTIVE_POLL_ERRORS) {
        throw err;
      }
      const retryDelay = Math.max(
        nextPollDelayMs(Math.max(step, consecutiveErrors - 1)),
        retryAfterMs(err),
      );
      if (Date.now() + retryDelay > deadline) {
        throw err;
      }
      await sleepVisibilityAware(retryDelay, signal);
      continue;
    }
    consecutiveErrors = 0;
    if (status === "succeeded") return;
    const delay = nextPollDelayMs(step);
    if (Date.now() + delay > deadline) {
      throw new Error(`timed out waiting for operation ${operationId}`);
    }
    step += 1;
    await sleepVisibilityAware(delay, signal);
  }
}

function registerPoller(
  tenant: string,
  byTenant: Map<string, Set<AbortController>>,
): {
  ac: AbortController;
  release: () => void;
} {
  const ac = new AbortController();
  activeOperationPollers.add(ac);
  let set = byTenant.get(tenant);
  if (!set) {
    set = new Set();
    byTenant.set(tenant, set);
  }
  set.add(ac);
  return {
    ac,
    release: () => {
      const cur = byTenant.get(tenant);
      if (cur) {
        cur.delete(ac);
        if (cur.size === 0) byTenant.delete(tenant);
      }
      activeOperationPollers.delete(ac);
    },
  };
}

const SNAPSHOT_AFFECTING_ACTIONS = new Set<InstanceAction>([
  "snapshot",
  "rebuild",
  "restore",
  "archive",
  "delete",
  "forceDelete",
]);
const AGENT_VERSION_AFFECTING_ACTIONS = new Set<InstanceAction>(["upgrade", "rebuild"]);
const INFINITE_DETAIL_FEEDS = new Set(["snapshots", "operations", "events"]);

export type InvalidateInstanceViewsOptions = {
  action?: InstanceAction;
};

type InfinitePagesShape = {
  pages: readonly unknown[];
  pageParams: readonly unknown[];
};

function isMultiPageInfiniteData(data: unknown): data is InfinitePagesShape {
  if (!data || typeof data !== "object") return false;
  const candidate = data as Partial<InfinitePagesShape>;
  return (
    Array.isArray(candidate.pages) &&
    Array.isArray(candidate.pageParams) &&
    candidate.pages.length > 1
  );
}

export async function invalidateInstanceViews(
  queryClient: QueryClient,
  tenant: string,
  ids: readonly string[] = [],
  options?: InvalidateInstanceViewsOptions,
): Promise<void> {
  const affected = new Set(ids);
  const includeSnapshots = !options?.action || SNAPSHOT_AFFECTING_ACTIONS.has(options.action);
  const includeAgentVersions =
    options?.action !== undefined && AGENT_VERSION_AFFECTING_ACTIONS.has(options.action);
  const allowedDetailSubkeys = new Set<string>(["operations", "events"]);
  if (includeSnapshots) allowedDetailSubkeys.add("snapshots");
  if (includeAgentVersions) allowedDetailSubkeys.add("agent-versions");

  if (affected.size > 0 && typeof queryClient.setQueriesData === "function") {
    queryClient.setQueriesData(
      {
        queryKey: [...instanceKeys.all(tenant), "detail"],
        predicate: ({ queryKey }) =>
          affected.has(String(queryKey[4])) &&
          typeof queryKey[5] === "string" &&
          INFINITE_DETAIL_FEEDS.has(queryKey[5]) &&
          allowedDetailSubkeys.has(queryKey[5]),
      },
      (old: unknown) =>
        isMultiPageInfiniteData(old)
          ? {
              pages: old.pages.slice(0, 1),
              pageParams: old.pageParams.slice(0, 1),
            }
          : old,
    );
  }

  await Promise.all([
    queryClient.invalidateQueries({ queryKey: instanceKeys.lists(tenant) }),
    queryClient.invalidateQueries({
      queryKey: [...instanceKeys.all(tenant), "detail"],
      predicate: ({ queryKey }) => {
        if (!affected.has(String(queryKey[4]))) return false;
        if (queryKey.length === 5) return true;
        return typeof queryKey[5] === "string" && allowedDetailSubkeys.has(queryKey[5]);
      },
    }),
    queryClient.invalidateQueries({ queryKey: dashboardKeys.instanceStats(tenant) }),
    queryClient.invalidateQueries({ queryKey: dashboardKeys.operationsAll(tenant) }),
    queryClient.invalidateQueries({ queryKey: operationKeys.lists(tenant) }),
  ]);
}

async function callInstanceAction(
  tenant: string,
  action: InstanceAction,
  inst: Target,
  opts: RunOptions,
) {
  const path = { instance: inst.id };
  const tenantHeader = { "X-OpenGent-Tenant": tenant };
  const headers = { ...tenantHeader, "Idempotency-Key": crypto.randomUUID() };
  switch (action) {
    case "upgrade":
      return api.instances.upgrade({
        path,
        headers,
        body: {
          ...(opts.runtimeVersionId ? { runtime_version_id: opts.runtimeVersionId } : {}),
          ...(opts.customImageId !== undefined ? { custom_image_id: opts.customImageId } : {}),
        },
      });
    case "pin":
      return api.instances.pin({ path, headers: tenantHeader });
    case "unpin":
      return api.instances.unpin({ path, headers: tenantHeader });
    case "keepAwake":
      return api.instances.keepAwake({ path, headers, body: { hours: opts.hours ?? 0 } });
    case "delete":
      return api.instances.delete({ path, headers });
    case "forceDelete":
      return api.instances.delete({ path, headers, query: { force: true } });
    case "snapshot":
      return api.instances.snapshot({ path, headers });
    case "rebuild":
      return api.instances.rebuild({
        path,
        headers,
        body: {
          skip_snapshot: false,
          snapshot_id: opts.snapshotId,
          ...(opts.targetId ? { target_id: opts.targetId } : {}),
          ...(opts.confirmSnapshotFallback ? { confirm_snapshot_fallback: true } : {}),
        },
      });
    case "restore":
      return api.instances.restore({
        path,
        headers,
        ...(opts.targetId ? { body: { target_id: opts.targetId } } : {}),
      });
    case "archive":
      return api.instances.archive({ path, headers, body: { reason: opts.reason ?? "" } });
    case "transfer":
      return api.instances.transfer({ path, headers, body: { owner_id: opts.ownerId ?? "" } });
    case "start":
    case "stop":
    case "hibernate":
    case "wake":
    case "restart":
    case "retry":
    case "undelete":
      return api.instances[action]({ path, headers });
  }
}

function useTenantPollers(tenant: string) {
  const controllersByTenantRef = useRef<Map<string, Set<AbortController>>>(new Map());
  useEffect(() => {
    const byTenant = controllersByTenantRef.current;
    return () => {
      const set = byTenant.get(tenant);
      if (!set) return;
      for (const ac of set) ac.abort();
      byTenant.delete(tenant);
    };
  }, [tenant]);
  return controllersByTenantRef;
}

async function executeInstanceAction(args: {
  tenant: string;
  action: InstanceAction;
  inst: Target;
  opts: RunOptions;
  t: ReturnType<typeof useTranslation<"instances">>["t"];
  i18n: ReturnType<typeof useTranslation<"instances">>["i18n"];
  queryClient: ReturnType<typeof useQueryClient>;
  router: ReturnType<typeof useRouter>;
  controllersByTenant: Map<string, Set<AbortController>>;
}): Promise<void> {
  const { tenant, action, inst, opts, t, i18n, queryClient, router, controllersByTenant } = args;
  const refreshSummary = () =>
    Promise.all(
      instanceSummaryFilters(tenant, inst.id).map((filter) =>
        queryClient.invalidateQueries(filter),
      ),
    );
  const refresh = () => {
    if (action === "pin" || action === "unpin") {
      return refreshSummary();
    }
    return invalidateInstanceViews(queryClient, tenant, [inst.id], { action });
  };
  const sessionEpoch = getSessionEpoch();
  const { ac, release } = registerPoller(tenant, controllersByTenant);
  let result: unknown;
  try {
    result = await callInstanceAction(tenant, action, inst, opts);
  } catch (err) {
    release();
    if (ac.signal.aborted) {
      return;
    }
    void refresh();
    const id = errorRequestId(err);
    toast.add({
      type: "error",
      title: errorMessage(err),
      description: id ? i18n.t("common:errors.requestId", { id }) : undefined,
    });
    throw err;
  }
  if (ac.signal.aborted) {
    release();
    if (getSessionEpoch() === sessionEpoch && action !== "pin" && action !== "unpin") {
      void queryClient.invalidateQueries({ queryKey: dashboardKeys.instanceStats(tenant) });
    }
    return;
  }
  const res = result as
    | { operation?: { id: string; status: string }; waiting_image?: boolean }
    | undefined;
  const op = res?.operation;
  if (action === "upgrade" && res?.waiting_image) {
    release();
    void refresh();
    toast.add({
      type: "info",
      title: t("upgrade.waitingImage"),
      description: t("upgrade.waitingImageHelp"),
    });
    return;
  }
  if (!op || op.status === "succeeded") {
    release();
    void refresh();
    toast.add({
      type: "success",
      title:
        action === "upgrade" && !op
          ? t("upgrade.nextStart")
          : t(`actions.${action}.done`, { name: inst.name }),
    });
    return;
  }
  void refreshSummary();
  const progress = toast.add({
    type: "loading",
    title: t(`actions.${action}.running`, { name: inst.name }),
    timeout: 0,
    actionProps: {
      children: t("operation.view"),
      onClick: () =>
        void router.navigate({
          to: "/t/$tenantSlug/operations/$operationId",
          params: { tenantSlug: tenant, operationId: op.id },
        }),
    },
  });
  void (async () => {
    try {
      await waitForOperationVisibilityAware(tenant, op.id, ac.signal);
      if (ac.signal.aborted) return;
      toast.update(progress, {
        type: "success",
        title: t(`actions.${action}.done`, { name: inst.name }),
        timeout: 5000,
      });
    } catch (err) {
      if (ac.signal.aborted) {
        toast.close?.(progress);
        return;
      }
      if (
        action === "rebuild" &&
        err instanceof OpenGentOperationError &&
        err.code === SNAPSHOT_FALLBACK_NOT_CONFIRMED
      ) {
        toast.update(progress, {
          type: "warning",
          title: t("rebuildFallback.failed", { name: inst.name }),
          description: t("rebuildFallback.description", { name: inst.name }),
          timeout: 0,
          actionProps: {
            children: t("rebuildFallback.confirm"),
            onClick: () =>
              void executeInstanceAction({
                ...args,
                action: "rebuild",
                opts: { ...opts, confirmSnapshotFallback: true },
              }).catch(() => undefined),
          },
        });
        return;
      }
      if (err instanceof OpenGentOperationError) {
        toast.update(progress, {
          type: "error",
          title: t(`actions.${action}.failed`, { name: inst.name }),
          description: failureText(describeFailure(err.code, err.message)),
          timeout: 0,
        });
        return;
      }
      toast.update(progress, {
        type: "warning",
        title: t("operation.pollFailed", { name: inst.name }),
        description: errorMessage(err),
        timeout: 0,
      });
    } finally {
      release();
      if (!ac.signal.aborted) {
        void refresh();
      } else if (getSessionEpoch() === sessionEpoch && action !== "pin" && action !== "unpin") {
        void queryClient.invalidateQueries({ queryKey: dashboardKeys.instanceStats(tenant) });
      }
    }
  })();
}

export function useInstanceAction(tenant: string) {
  const { t, i18n } = useTranslation("instances");
  const queryClient = useQueryClient();
  const router = useRouter();
  const controllersByTenantRef = useTenantPollers(tenant);

  return (action: InstanceAction, inst: Target, opts: RunOptions = {}): Promise<void> =>
    executeInstanceAction({
      tenant,
      action,
      inst,
      opts,
      t,
      i18n,
      queryClient,
      router,
      controllersByTenant: controllersByTenantRef.current,
    });
}

type BulkTargetOutcome =
  | { kind: "succeeded" }
  | { kind: "failed"; detail: string }
  | { kind: "unknown"; detail: string };

function bulkFailureDetail(err: unknown): string {
  if (!(err instanceof OpenGentOperationError)) return errorMessage(err);
  const { reason, detail } = describeFailure(err.code, err.message);
  return failureText({ reason, detail });
}

type PendingBulkOp = {
  idx: number;
  inst: Target;
  opId: string;
  consecutiveErrors: number;
  retryAfterUntil: number;
};

async function executeBulkInstanceAction(args: {
  tenant: string;
  action: InstanceAction;
  targets: Target[];
  t: ReturnType<typeof useTranslation<"instances">>["t"];
  i18n: ReturnType<typeof useTranslation<"instances">>["i18n"];
  queryClient: ReturnType<typeof useQueryClient>;
  controllersByTenant: Map<string, Set<AbortController>>;
}): Promise<void> {
  const { tenant, action, targets, t, i18n, queryClient, controllersByTenant } = args;
  if (targets.length === 0) return;
  const listSep = i18n.language.startsWith("zh") ? "；" : "; ";
  const actionLabel = t(`actions.${action}.label` as never);
  const progress = toast.add({
    type: "loading",
    title: t("bulk.running", { action: actionLabel, count: targets.length }),
    timeout: 0,
  });
  const sessionEpoch = getSessionEpoch();
  const { ac, release } = registerPoller(tenant, controllersByTenant);
  const failures: string[] = [];
  const unknown: string[] = [];
  let succeeded = 0;
  let dispatched = false;
  try {
    const outcomes = new Array<BulkTargetOutcome | undefined>(targets.length);
    const pendingOps: PendingBulkOp[] = [];
    let nextIdx = 0;
    const workerCount = Math.min(BULK_ACTION_CONCURRENCY, targets.length);
    await Promise.all(
      Array.from({ length: workerCount }, async () => {
        while (!ac.signal.aborted) {
          const idx = nextIdx;
          if (idx >= targets.length) return;
          nextIdx += 1;
          const inst = targets[idx]!;
          try {
            const result = (await callInstanceAction(tenant, action, inst, {})) as
              | { operation?: { id: string; status: string } }
              | undefined;
            dispatched = true;
            if (ac.signal.aborted) return;
            const op = result?.operation;
            if (op && op.status !== "succeeded") {
              pendingOps.push({
                idx,
                inst,
                opId: op.id,
                consecutiveErrors: 0,
                retryAfterUntil: 0,
              });
            } else {
              outcomes[idx] = { kind: "succeeded" };
            }
          } catch (err) {
            if (ac.signal.aborted) return;
            outcomes[idx] = { kind: "failed", detail: bulkFailureDetail(err) };
          }
        }
      }),
    );

    if (ac.signal.aborted) {
      toast.close?.(progress);
      return;
    }

    const deadline = Date.now() + OPERATION_POLL_TIMEOUT_MS;
    let cursor = 0;
    let idleStep = 0;
    let unpolledInSweep = pendingOps.length;

    while (pendingOps.length > 0 && !ac.signal.aborted) {
      try {
        await waitUntilActive(ac.signal);
      } catch {
        break;
      }
      if (ac.signal.aborted) break;

      const now = Date.now();
      const scanBudget = Math.min(pendingOps.length, Math.max(1, unpolledInSweep));
      const batch: PendingBulkOp[] = [];
      let scanned = 0;
      while (scanned < scanBudget && batch.length < BULK_POLL_BATCH_SIZE) {
        const candidate = pendingOps[(cursor + scanned) % pendingOps.length]!;
        scanned += 1;
        if (candidate.retryAfterUntil <= now) {
          batch.push(candidate);
        }
      }

      if (batch.length === 0) {
        let earliestReadyAt = Infinity;
        for (const item of pendingOps) {
          if (item.retryAfterUntil < earliestReadyAt) {
            earliestReadyAt = item.retryAfterUntil;
          }
        }
        if (earliestReadyAt <= now) {
          cursor = (cursor + scanned) % pendingOps.length;
          unpolledInSweep = pendingOps.length;
          continue;
        }
        const waitMs = Math.max(0, earliestReadyAt - now);
        if (now + waitMs > deadline) {
          for (const item of pendingOps) {
            outcomes[item.idx] = {
              kind: "unknown",
              detail: errorMessage(new Error(`timed out waiting for operation ${item.opId}`)),
            };
          }
          pendingOps.length = 0;
          break;
        }
        try {
          await sleepVisibilityAware(waitMs, ac.signal);
        } catch {
          break;
        }
        unpolledInSweep = pendingOps.length;
        continue;
      }

      const resolvedIds = new Set<string>();
      await Promise.all(
        batch.map(async (item) => {
          try {
            const status = await pollOperationOnce(tenant, item.opId, ac.signal);
            item.consecutiveErrors = 0;
            item.retryAfterUntil = 0;
            if (status === "succeeded") {
              outcomes[item.idx] = { kind: "succeeded" };
              resolvedIds.add(item.opId);
            }
          } catch (pollErr) {
            if (ac.signal.aborted) return;
            if (pollErr instanceof OpenGentOperationError) {
              outcomes[item.idx] = { kind: "failed", detail: bulkFailureDetail(pollErr) };
              resolvedIds.add(item.opId);
            } else if (!isTransientPollError(pollErr)) {
              outcomes[item.idx] = { kind: "unknown", detail: errorMessage(pollErr) };
              resolvedIds.add(item.opId);
            } else {
              item.consecutiveErrors += 1;
              const hintMs = retryAfterMs(pollErr);
              if (hintMs > 0) {
                item.retryAfterUntil = Math.max(item.retryAfterUntil, Date.now() + hintMs);
              }
              if (item.consecutiveErrors > MAX_CONSECUTIVE_POLL_ERRORS) {
                outcomes[item.idx] = { kind: "unknown", detail: errorMessage(pollErr) };
                resolvedIds.add(item.opId);
              }
            }
          }
        }),
      );

      if (ac.signal.aborted) break;

      unpolledInSweep -= scanned;

      if (resolvedIds.size > 0) {
        let writeIdx = 0;
        let removedBeforeCursor = 0;
        for (let readIdx = 0; readIdx < pendingOps.length; readIdx += 1) {
          const item = pendingOps[readIdx]!;
          if (resolvedIds.has(item.opId)) {
            if (readIdx < cursor) removedBeforeCursor += 1;
          } else {
            pendingOps[writeIdx] = item;
            writeIdx += 1;
          }
        }
        pendingOps.length = writeIdx;
        cursor =
          pendingOps.length > 0
            ? (cursor - removedBeforeCursor + Math.max(0, scanned - resolvedIds.size)) %
              pendingOps.length
            : 0;
        idleStep = 0;
        if (pendingOps.length === 0) break;
        if (unpolledInSweep > 0) continue;
      } else {
        cursor = (cursor + scanned) % pendingOps.length;
      }

      if (unpolledInSweep <= 0) {
        unpolledInSweep = pendingOps.length;
      }

      const nowAfter = Date.now();
      let earliestReadyAt = Infinity;
      for (const item of pendingOps) {
        if (item.retryAfterUntil < earliestReadyAt) {
          earliestReadyAt = item.retryAfterUntil;
        }
      }
      const retryWaitMs = earliestReadyAt > nowAfter ? earliestReadyAt - nowAfter : 0;
      const delay = Math.max(nextPollDelayMs(idleStep), retryWaitMs);
      if (nowAfter + delay > deadline) {
        for (const item of pendingOps) {
          outcomes[item.idx] = {
            kind: "unknown",
            detail: errorMessage(new Error(`timed out waiting for operation ${item.opId}`)),
          };
        }
        pendingOps.length = 0;
        break;
      }
      if (resolvedIds.size === 0) {
        idleStep += 1;
      }
      try {
        await sleepVisibilityAware(delay, ac.signal);
      } catch {
        break;
      }
    }

    if (ac.signal.aborted) {
      toast.close?.(progress);
      return;
    }

    const colon = i18n.language.startsWith("zh") ? "：" : ": ";
    outcomes.forEach((outcome, idx) => {
      const inst = targets[idx]!;
      if (!outcome || outcome.kind === "succeeded") {
        succeeded += 1;
      } else if (outcome.kind === "unknown") {
        unknown.push(`${inst.name}${colon}${outcome.detail}`);
      } else {
        failures.push(`${inst.name}${colon}${outcome.detail}`);
      }
    });
  } finally {
    release();
    if (!ac.signal.aborted) {
      void invalidateInstanceViews(
        queryClient,
        tenant,
        targets.map((target) => target.id),
        { action },
      );
    } else if (
      dispatched &&
      getSessionEpoch() === sessionEpoch &&
      action !== "pin" &&
      action !== "unpin"
    ) {
      void queryClient.invalidateQueries({ queryKey: dashboardKeys.instanceStats(tenant) });
    }
  }
  if (failures.length === 0 && unknown.length === 0) {
    toast.update(progress, {
      type: "success",
      title: t("bulk.done", { action: actionLabel, count: succeeded }),
      timeout: 5000,
    });
  } else if (failures.length === 0 && succeeded === 0 && unknown.length > 0) {
    toast.update(progress, {
      type: "warning",
      title: t("bulk.pollUnknown", { action: actionLabel, count: unknown.length }),
      description: unknown.slice(0, 3).join(listSep),
      timeout: 0,
    });
  } else if (succeeded === 0 && unknown.length === 0) {
    toast.update(progress, {
      type: "error",
      title: t("bulk.failed", { action: actionLabel, count: failures.length }),
      description: failures.slice(0, 3).join(listSep),
      timeout: 0,
    });
  } else if (unknown.length === 0) {
    toast.update(progress, {
      type: "warning",
      title: t("bulk.partial", {
        action: actionLabel,
        succeeded,
        failed: failures.length,
      }),
      description: failures.slice(0, 3).join(listSep),
      timeout: 0,
    });
  } else {
    toast.update(progress, {
      type: "warning",
      title: t("bulk.partialUnknown", {
        action: actionLabel,
        succeeded,
        failed: failures.length,
        unknown: unknown.length,
      }),
      description: [...failures, ...unknown].slice(0, 3).join(listSep),
      timeout: 0,
    });
  }
}

export function useBulkInstanceAction(tenant: string) {
  const { t, i18n } = useTranslation("instances");
  const queryClient = useQueryClient();
  const controllersByTenantRef = useTenantPollers(tenant);

  return (action: InstanceAction, targets: Target[]): Promise<void> =>
    executeBulkInstanceAction({
      tenant,
      action,
      targets,
      t,
      i18n,
      queryClient,
      controllersByTenant: controllersByTenantRef.current,
    });
}
