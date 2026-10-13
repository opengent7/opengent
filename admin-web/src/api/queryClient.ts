import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient } from "@tanstack/react-query";

/** 4xx（除 408 / 429）不重试：权限、校验与不存在的错误重试也不会成功。 */
function shouldRetry(failureCount: number, error: unknown): boolean {
  if (error instanceof OpenGentApiError && error.status >= 400 && error.status < 500) {
    return error.status === 408 || error.status === 429 ? failureCount < 2 : false;
  }
  return failureCount < 2;
}

export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: shouldRetry, staleTime: 15_000, refetchOnWindowFocus: false },
      mutations: { retry: false },
    },
  });
}
