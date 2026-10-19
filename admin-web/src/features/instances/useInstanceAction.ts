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
/** 操作专用参数：保持唤醒时长、重建快照、归档原因或转移后的所有者。 */
export type RunOptions = {
  runtimeVersionId?: string;
  hours?: number;
  snapshotId?: string;
  reason?: string;
  ownerId?: string;
};

/** 实例状态同时出现在实例页与概览卡片；操作后精确失效这两组缓存。 */
export async function invalidateInstanceViews(
  queryClient: QueryClient,
  tenant: string,
): Promise<void> {
  await Promise.all([
    queryClient.invalidateQueries({ queryKey: instanceKeys.all(tenant) }),
    queryClient.invalidateQueries({ queryKey: dashboardKeys.instances(tenant) }),
  ]);
}

/**
 * 执行实例操作：202 操作以 toast 展示进度并等待完成（AGENTS.md §4.3）；同步完成的操作（钉住等）直接提示。
 * 每个请求带 Idempotency-Key，网络重试不会重复执行。
 */
export function useInstanceAction(tenant: string) {
  const { t } = useTranslation("instances");
  const queryClient = useQueryClient();
  const router = useRouter();
  const refresh = () => invalidateInstanceViews(queryClient, tenant);

  async function call(action: InstanceAction, inst: Target, opts: RunOptions) {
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
          body: { skip_snapshot: false, snapshot_id: opts.snapshotId },
        });
      case "restore":
        return api.instances.restore({ path, headers });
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

  return async function run(
    action: InstanceAction,
    inst: Target,
    opts: RunOptions = {},
  ): Promise<void> {
    let result: unknown;
    try {
      result = await call(action, inst, opts);
    } catch (err) {
      const id = errorRequestId(err);
      toast.add({
        type: "error",
        title: errorMessage(err),
        description: id ? `request_id: ${id}` : undefined,
      });
      throw err;
    } finally {
      void refresh();
    }
    const op = (result as { operation?: { id: string; status: string } } | undefined)?.operation;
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
    try {
      await waitForOperation(api, op.id, { intervalMs: 1500 });
      toast.update(progress, {
        type: "success",
        title: t(`actions.${action}.done`, { name: inst.name }),
        timeout: 5000,
      });
    } catch (err) {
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
  };
}
