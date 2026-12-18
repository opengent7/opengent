import type { OpenGentClient } from "./client";
import { OpenGentOperationError } from "./errors";
import type { ResultOf } from "./types";

export type Operation = ResultOf<"instances", "getOperation">;
export type InstanceEnvironmentView = Pick<
  ResultOf<"instances", "get">,
  "environment_id" | "environment_id_status" | "environment_id_pending"
>;

export function environmentIdApplied(instance: InstanceEnvironmentView): boolean {
  return (
    typeof instance.environment_id === "string" &&
    instance.environment_id.length > 0 &&
    instance.environment_id_status === "applied" &&
    instance.environment_id_pending === false
  );
}

export type WaitOptions = {
  timeoutMs?: number;
  intervalMs?: number;
  headers?: Record<string, string>;
  signal?: AbortSignal;
};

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
