import type { ErrorCode } from "./gen/errorCodes";

export class OpenGentApiError extends Error {
  override readonly name = "OpenGentApiError";

  constructor(
    readonly status: number,
    readonly code: ErrorCode | (string & {}),
    message: string,
    readonly details: Record<string, unknown> = {},
    readonly requestId?: string,
  ) {
    super(message);
  }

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

export class OpenGentOperationError extends Error {
  override readonly name = "OpenGentOperationError";

  constructor(
    readonly operationId: string,
    readonly code: string,
    message: string,
  ) {
    super(message);
  }
}
