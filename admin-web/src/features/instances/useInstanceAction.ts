import { OpenGentOperationError, waitForOperation } from "@opengent/sdk";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage, errorRequestId } from "~/api/errors";
import { toast } from "~/components/ui/toast";
import { dashboardKeys } from "~/features/dashboard/api";
import type { InstanceAction } from "~/features/instances/actions";
import { instanceKeys } from "~/features/instances/api";

type Target = { id: string; name: string };
export type RunOptions = {
  runtimeVersionId?: string;
  hours?: number;
  snapshotId?: string;
  targetId?: string;
  reason?: string;
  ownerId?: string;
  confirmSnapshotFallback?: boolean;
};

export const SNAPSHOT_FALLBACK_NOT_CONFIRMED = "SNAPSHOT_FALLBACK_NOT_CONFIRMED";

export async function invalidateInstanceViews(
  queryClient: QueryClient,
  tenant: string,
): Promise<void> {
  await Promise.all([
    queryClient.invalidateQueries({ queryKey: instanceKeys.all(tenant) }),
    queryClient.invalidateQueries({ queryKey: dashboardKeys.instanceStats(tenant) }),
  ]);
}

async function callInstanceAction(
  tenant: string,
  action: InstanceAction,
  inst: Target,
  opts: RunOptions,
) {
  const path = { instance: inst.id };
  const headers = { "Idempotency-Key": crypto.randomUUID() };
  switch (action) {
    case "upgrade":
      return api.instances.upgrade({
        path,
        headers: { ...headers, "X-OpenGent-Tenant": tenant },
        body: { runtime_version_id: opts.runtimeVersionId },
      });
    case "pin":
      return api.instances.pin({ path });
    case "unpin":
      return api.instances.unpin({ path });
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

export function useInstanceAction(tenant: string) {
  const { t, i18n } = useTranslation("instances");
  const queryClient = useQueryClient();
  const router = useRouter();
  const refresh = () => invalidateInstanceViews(queryClient, tenant);

  return async function run(
    action: InstanceAction,
    inst: Target,
    opts: RunOptions = {},
  ): Promise<void> {
    let result: unknown;
    try {
      result = await callInstanceAction(tenant, action, inst, opts);
    } catch (err) {
      const id = errorRequestId(err);
      toast.add({
        type: "error",
        title: errorMessage(err),
        description: id ? i18n.t("common:errors.requestId", { id }) : undefined,
      });
      throw err;
    } finally {
      void refresh();
    }
    const res = result as
      | { operation?: { id: string; status: string }; waiting_image?: boolean }
      | undefined;
    const op = res?.operation;
    if (action === "upgrade" && res?.waiting_image) {
      toast.add({
        type: "info",
        title: t("upgrade.waitingImage"),
        description: t("upgrade.waitingImageHelp"),
      });
      return;
    }
    if (!op || op.status === "succeeded") {
      toast.add({
        type: "success",
        title:
          action === "upgrade" && !op
            ? t("upgrade.nextStart")
            : t(`actions.${action}.done`, { name: inst.name }),
      });
      return;
    }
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
    // 202 受理后在后台轮询操作进度，不阻塞确认弹窗关闭；4xx/5xx 已在上方抛回弹窗。
    void (async () => {
      try {
        await waitForOperation(api, op.id, { intervalMs: 1500 });
        toast.update(progress, {
          type: "success",
          title: t(`actions.${action}.done`, { name: inst.name }),
          timeout: 5000,
        });
      } catch (err) {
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
                void run("rebuild", inst, { ...opts, confirmSnapshotFallback: true }).catch(
                  () => undefined,
                ),
            },
          });
          return;
        }
        const detail = err instanceof OpenGentOperationError ? err.message : errorMessage(err);
        toast.update(progress, {
          type: "error",
          title: t(`actions.${action}.failed`, { name: inst.name }),
          description: detail,
          timeout: 0,
        });
      } finally {
        void refresh();
      }
    })();
  };
}

export function useBulkInstanceAction(tenant: string) {
  const { t, i18n } = useTranslation("instances");
  const queryClient = useQueryClient();
  const listSep = i18n.language.startsWith("zh") ? "；" : "; ";

  return async function runBulk(action: InstanceAction, targets: Target[]): Promise<void> {
    if (targets.length === 0) return;
    const actionLabel = t(`actions.${action}.label` as never);
    const progress = toast.add({
      type: "loading",
      title: t("bulk.running", { action: actionLabel, count: targets.length }),
      timeout: 0,
    });
    const failures: string[] = [];
    let succeeded = 0;
    try {
      const results = await Promise.allSettled(
        targets.map(async (inst) => {
          const result = (await callInstanceAction(tenant, action, inst, {})) as
            | { operation?: { id: string; status: string } }
            | undefined;
          const op = result?.operation;
          if (op && op.status !== "succeeded") {
            await waitForOperation(api, op.id, { intervalMs: 1500 });
          }
        }),
      );
      results.forEach((r, idx) => {
        if (r.status === "fulfilled") {
          succeeded += 1;
        } else {
          const inst = targets[idx]!;
          const detail =
            r.reason instanceof OpenGentOperationError ? r.reason.message : errorMessage(r.reason);
          const colon = i18n.language.startsWith("zh") ? "：" : ": ";
          failures.push(`${inst.name}${colon}${detail}`);
        }
      });
    } finally {
      void invalidateInstanceViews(queryClient, tenant);
    }
    if (failures.length === 0) {
      toast.update(progress, {
        type: "success",
        title: t("bulk.done", { action: actionLabel, count: succeeded }),
        timeout: 5000,
      });
    } else if (succeeded === 0) {
      toast.update(progress, {
        type: "error",
        title: t("bulk.failed", { action: actionLabel, count: failures.length }),
        description: failures.slice(0, 3).join(listSep),
        timeout: 0,
      });
    } else {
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
    }
  };
}
