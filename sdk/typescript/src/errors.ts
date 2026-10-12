import type { ErrorCode } from "./gen/errorCodes";

/** 平台 API 返回的错误（AGENTS.md §7）。以 code 判断错误类型，不要解析 message。 */
export class OpenGentApiError extends Error {
  override readonly name = "OpenGentApiError";

  constructor(
    /** HTTP 状态码。 */
    readonly status: number,
    /** 错误码（ErrorCodes 中的常量，或更新版本服务端新增的错误码）。 */
    readonly code: ErrorCode | (string & {}),
    message: string,
    readonly details: Record<string, unknown> = {},
    readonly requestId?: string,
  ) {
    super(message);
  }

  /** 从响应构造错误；响应体不是平台错误格式时使用通用错误码。 */
  static async fromResponse(response: Response, body?: unknown): Promise<OpenGentApiError> {
    let payload = body;
    if (payload === undefined) {
      try {
        payload = await response.clone().json();
      } catch {
        payload = undefined;
      }
    }
    const err = (
      payload as
        | { error?: { code?: unknown; message?: unknown; details?: unknown; request_id?: unknown } }
        | undefined
    )?.error;
    const requestId =
      (typeof err?.request_id === "string" ? err.request_id : undefined) ??
      response.headers.get("X-Request-ID") ??
      undefined;
    if (err && typeof err.code === "string") {
      return new OpenGentApiError(
        response.status,
        err.code,
        typeof err.message === "string" ? err.message : err.code,
        typeof err.details === "object" && err.details !== null
          ? (err.details as Record<string, unknown>)
          : {},
        requestId,
      );
    }
    return new OpenGentApiError(
      response.status,
      response.status >= 500 ? "INTERNAL" : "UNKNOWN",
      response.statusText || "request failed",
      {},
      requestId,
    );
  }
}

/** 等待操作完成时，操作失败。 */
export class OpenGentOperationError extends Error {
  override readonly name = "OpenGentOperationError";

  constructor(
    readonly operationId: string,
    /** 失败原因码（例如 NO_CAPACITY、RUNTIME_NOT_READY）。 */
    readonly code: string,
    message: string,
  ) {
    super(message);
  }
}
