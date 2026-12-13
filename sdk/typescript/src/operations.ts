import type { OpenGentClient } from "./client";
import { OpenGentOperationError } from "./errors";
import type { ResultOf } from "./types";

export type Operation = ResultOf<"instances", "getOperation">;
export type InstanceEnvironmentView = Pick<
  ResultOf<"instances", "get">,
  "environment_id" | "environment_id_status" | "environment_id_pending"
>;

/** 报告实例是否已确认采用平台分配的 environment_id（兼容省略新字段的旧服务端响应）。 */
export function environmentIdApplied(instance: InstanceEnvironmentView): boolean {
  return (
    typeof instance.environment_id === "string" &&
    instance.environment_id.length > 0 &&
    instance.environment_id_status === "applied" &&
    instance.environment_id_pending === false
  );
}

export type WaitOptions = {
  /** 超时（毫秒），默认 10 分钟。 */
  timeoutMs?: number;
  /** 轮询间隔（毫秒），默认 1 秒。 */
  intervalMs?: number;
  /** 附加请求头（如显式固定 X-OpenGent-Tenant，防止轮询期间租户切换漂移）。 */
  headers?: Record<string, string>;
  signal?: AbortSignal;
};

/**
 * 等待异步操作完成：成功时返回操作；失败时抛出 OpenGentOperationError；超时抛出 Error。
 * 只做轮询，不在 SDK 中复制状态机等业务规则。
 */
export async function waitForOperation(
  client: OpenGentClient,
  operationId: string,
  options: WaitOptions = {},
): Promise<Operation> {
  const { timeoutMs = 10 * 60_000, intervalMs = 1000, headers, signal } = options;
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    if (signal?.aborted) throw signal.reason ?? new DOMException("Aborted", "AbortError");
    const op = await client.instances.getOperation({
      path: { operation: operationId },
      ...(headers ? { headers } : {}),
      signal,
    });
    if (op.status === "succeeded") return op;
    if (op.status === "failed") {
      throw new OpenGentOperationError(
        operationId,
        op.error_code ?? "OPERATION_FAILED",
        op.error_message || `operation ${operationId} failed`,
      );
    }
    if (Date.now() + intervalMs > deadline)
      throw new Error(`timed out waiting for operation ${operationId}`);
    await new Promise<void>((resolve, reject) => {
      if (signal?.aborted) return reject(signal.reason);
      const onAbort = () => {
        clearTimeout(t);
        reject(signal?.reason);
      };
      const t = setTimeout(() => {
        signal?.removeEventListener("abort", onAbort);
        resolve();
      }, intervalMs);
      signal?.addEventListener("abort", onAbort, { once: true });
    });
  }
}
