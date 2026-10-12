import type { OpenGentClient } from "./client";
import { OpenGentOperationError } from "./errors";
import type { ResultOf } from "./types";

export type Operation = ResultOf<"instances", "getOperation">;

export type WaitOptions = {
  /** 超时（毫秒），默认 10 分钟。 */
  timeoutMs?: number;
  /** 轮询间隔（毫秒），默认 1 秒。 */
  intervalMs?: number;
  signal?: AbortSignal;
};

/**
 * 等待异步操作完成（AGENTS.md §7）：成功时返回操作；失败时抛出 OpenGentOperationError；超时抛出 Error。
 * 只做轮询，不在 SDK 中复制状态机等业务规则。
 */
export async function waitForOperation(
  client: OpenGentClient,
  operationId: string,
  options: WaitOptions = {},
): Promise<Operation> {
  const { timeoutMs = 10 * 60_000, intervalMs = 1000, signal } = options;
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    const op = await client.instances.getOperation({ path: { operation: operationId }, signal });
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
      const t = setTimeout(resolve, intervalMs);
      signal?.addEventListener("abort", () => (clearTimeout(t), reject(signal.reason)), {
        once: true,
      });
    });
  }
}
