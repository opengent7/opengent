import { type QueryKey, useMutation, useQueryClient } from "@tanstack/react-query";

import { errorMessage, errorRequestId } from "~/api/errors";
import { toast } from "~/components/ui/toast";
import { i18n } from "~/i18n";

type Options<TVars, TResult> = {
  mutationFn: (vars: TVars) => Promise<TResult>;
  success?: string | ((result: TResult, vars: TVars) => string | undefined);
  invalidate?: QueryKey[];
  onSuccess?: (result: TResult, vars: TVars) => unknown;
  error?: (err: unknown) => string;
};

/** 写操作封装：自动提示与缓存失效；错误仍会重抛给调用方（使对话框保持打开）。 */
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
        description: id ? i18n.t("common:errors.requestId", { id }) : undefined,
      });
    },
  });
}
