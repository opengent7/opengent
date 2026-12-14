import { type QueryKey, useMutation, useQueryClient } from "@tanstack/react-query";

import { errorMessage, errorRequestId } from "~/api/errors";
import { toast } from "~/components/ui/toast";
import { getSessionEpoch } from "~/features/auth/session";
import { i18n } from "~/i18n";

type Options<TVars, TResult> = {
  mutationFn: (vars: TVars) => Promise<TResult>;
  success?: string | ((result: TResult, vars: TVars) => string | undefined);
  invalidate?: QueryKey[];
  onSuccess?: (result: TResult, vars: TVars) => unknown;
  error?: (err: unknown) => string;
  /** 为 false 时不弹错误 Toast，用于已在表单内用 <ErrorAlert> 展示错误的场景，避免同一错误提示两次。 */
  toastError?: boolean;
};

/** 写操作封装：自动提示与缓存失效；写操作不离线排队，并按会话代数拦截退出/切账号后的迟到回调与缓存回填。 */
export function useApiMutation<TVars = void, TResult = unknown>(opts: Options<TVars, TResult>) {
  const queryClient = useQueryClient();
  return useMutation({
    networkMode: "always",
    mutationFn: opts.mutationFn,
    onMutate: () => getSessionEpoch(),
    onSuccess: async (result, vars, epoch) => {
      if (getSessionEpoch() !== epoch) return;
      await Promise.all(
        (opts.invalidate ?? []).map((queryKey) => queryClient.invalidateQueries({ queryKey })),
      );
      if (getSessionEpoch() !== epoch) return;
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
    onError: (err, _vars, epoch) => {
      if (getSessionEpoch() !== epoch) return;
      if (opts.toastError === false) return;
      const id = errorRequestId(err);
      toast.add({
        type: "error",
        title: opts.error ? opts.error(err) : errorMessage(err),
        description: id ? i18n.t("common:errors.requestId", { id }) : undefined,
      });
    },
  });
}
