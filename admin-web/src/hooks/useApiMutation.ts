import { type QueryKey, useMutation, useQueryClient } from "@tanstack/react-query";

import { errorMessage, errorRequestId } from "~/api/errors";
import { toast } from "~/components/ui/toast";

type Options<TVars, TResult> = {
  mutationFn: (vars: TVars) => Promise<TResult>;
  /** 成功提示；不传时不提示。 */
  success?: string | ((result: TResult, vars: TVars) => string | undefined);
  /** 成功后精确失效的 query key（AGENTS.md §4.6）。 */
  invalidate?: QueryKey[];
  onSuccess?: (result: TResult, vars: TVars) => unknown;
  /** 失败提示文案；不传时按错误码使用通用文案。用于同一错误码在不同操作中含义不同的场景。 */
  error?: (err: unknown) => string;
};

/** 写操作：成功后失效相关缓存并提示，失败时按错误码提示（附 request_id）。错误同时抛给调用方（对话框保持打开）。 */
export function useApiMutation<TVars = void, TResult = unknown>(opts: Options<TVars, TResult>) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: opts.mutationFn,
    onSuccess: async (result, vars) => {
      await Promise.all(
        (opts.invalidate ?? []).map((queryKey) => queryClient.invalidateQueries({ queryKey })),
      );
      const success =
        typeof opts.success === "function" ? opts.success(result, vars) : opts.success;
      if (success) {
        toast.add({
          type: "success",
          title: success,
        });
      }
      await opts.onSuccess?.(result, vars);
    },
    onError: (err) => {
      const id = errorRequestId(err);
      toast.add({
        type: "error",
        title: opts.error ? opts.error(err) : errorMessage(err),
        description: id ? `request_id: ${id}` : undefined,
      });
    },
  });
}
