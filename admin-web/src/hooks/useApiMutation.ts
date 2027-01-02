import {
  type InvalidateQueryFilters,
  type QueryKey,
  useMutation,
  type UseMutationResult,
  useQueryClient,
} from "@tanstack/react-query";

import { errorMessage, errorRequestId } from "~/api/errors";
import { toast } from "~/components/ui/toast";
import { getSessionEpoch } from "~/features/auth/session";
import { i18n } from "~/i18n";

type Options<TVars, TResult> = {
  mutationFn: (vars: TVars) => Promise<TResult>;
  success?: string | ((result: TResult, vars: TVars) => string | undefined);
  invalidate?: QueryKey[];
  invalidateFilters?: (vars: TVars, result: TResult) => InvalidateQueryFilters[];
  awaitInvalidation?: boolean;
  onSuccess?: (result: TResult, vars: TVars) => unknown;
  error?: (err: unknown) => string;
  toastError?: boolean;
};

export function useApiMutation<TVars = void, TResult = unknown>(
  opts: Options<TVars, TResult>,
): UseMutationResult<TResult, Error, TVars, number> {
  const queryClient = useQueryClient();
  const {
    context,
    data,
    error,
    failureCount,
    failureReason,
    isError,
    isIdle,
    isPaused,
    isPending,
    isSuccess,
    mutate,
    mutateAsync,
    reset,
    status,
    submittedAt,
    variables,
  } = useMutation({
    networkMode: "always",
    mutationFn: opts.mutationFn,
    onMutate: () => getSessionEpoch(),
    onSuccess: async (result, vars, epoch) => {
      if (getSessionEpoch() !== epoch) return;
      const filters = [
        ...(opts.invalidate ?? []).map((queryKey) => ({ queryKey })),
        ...(opts.invalidateFilters?.(vars, result) ?? []),
      ];
      if (filters.length > 0) {
        const invalidations = Promise.all(
          filters.map((filter) => queryClient.invalidateQueries(filter)),
        );
        if (opts.awaitInvalidation === false) {
          void invalidations.catch(() => undefined);
        } else {
          await invalidations;
          if (getSessionEpoch() !== epoch) return;
        }
      }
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

  return {
    context,
    data,
    error,
    failureCount,
    failureReason,
    isError,
    isIdle,
    isPaused,
    isPending,
    isSuccess,
    mutate,
    mutateAsync,
    reset,
    status,
    submittedAt,
    variables,
  } as UseMutationResult<TResult, Error, TVars, number>;
}
