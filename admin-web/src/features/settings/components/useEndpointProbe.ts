import { useMutation } from "@tanstack/react-query";
import { useState } from "react";

import { errorMessage } from "~/api/errors";
import { toast } from "~/components/ui/toast";

type ProbeResult = {
  ok: boolean;
  latency_ms?: number;
  error_class?: string;
  status_code?: number;
};

type UseEndpointProbeOptions<T extends { id: string; name: string }> = {
  mutationFn: (item: T) => Promise<ProbeResult>;
  okTitle: (item: T, ms: number | undefined) => string;
  failedTitle: (item: T, reason: string) => string;
  onSuccess?: (res: ProbeResult, item: T) => void;
};

export function useEndpointProbe<T extends { id: string; name: string }>({
  mutationFn,
  okTitle,
  failedTitle,
  onSuccess,
}: UseEndpointProbeOptions<T>) {
  const [testingIds, setTestingIds] = useState<Set<string>>(() => new Set());

  const mutation = useMutation({
    mutationFn,
    onMutate: (item) =>
      setTestingIds((prev) => {
        const next = new Set(prev);
        next.add(item.id);
        return next;
      }),
    onSuccess: (res, item) => {
      onSuccess?.(res, item);
      if (res.ok) {
        toast.add({
          type: "success",
          title: okTitle(item, res.latency_ms),
        });
      } else {
        toast.add({
          type: "error",
          title: failedTitle(
            item,
            res.error_class
              ? `${res.error_class}${res.status_code ? ` (HTTP ${res.status_code})` : ""}`
              : `HTTP ${res.status_code ?? 0}`,
          ),
        });
      }
    },
    onError: (err) => toast.add({ type: "error", title: errorMessage(err) }),
    onSettled: (_data, _err, item) =>
      setTestingIds((prev) => {
        const next = new Set(prev);
        next.delete(item.id);
        return next;
      }),
  });

  return { testingIds, probe: mutation };
}
