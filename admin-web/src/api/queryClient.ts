import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient } from "@tanstack/react-query";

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
      // 写操作禁止在离线时静默挂起等待重连，防止切换租户后在错误租户上下文中延迟重放。
      mutations: { retry: false, networkMode: "always" },
    },
  });
}
