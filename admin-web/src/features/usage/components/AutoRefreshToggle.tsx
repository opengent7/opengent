import { type QueryKey, useIsFetching, useQueryClient } from "@tanstack/react-query";
import { RefreshCwIcon } from "~/components/icons";
import { useEffect, useRef, useState } from "react";

import { backoffPollInterval } from "~/api/polling";
import { Button } from "~/components/ui/button";

type AutoRefreshToggleProps = {
  queryKey: QueryKey;
  label: string;
  intervalMs?: number;
};

export function AutoRefreshToggle({
  queryKey,
  label,
  intervalMs = 10_000,
}: AutoRefreshToggleProps) {
  const queryClient = useQueryClient();
  const [autoRefresh, setAutoRefresh] = useState(false);
  const fetchingCount = useIsFetching({ queryKey, exact: true });
  const queryKeyRef = useRef(queryKey);
  useEffect(() => {
    queryKeyRef.current = queryKey;
  });

  useEffect(() => {
    if (!autoRefresh) return;
    const id = window.setInterval(() => {
      if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
      const query = queryClient
        .getQueryCache()
        .find({ queryKey: queryKeyRef.current, exact: true });
      if (!query || query.state.fetchStatus === "fetching") return;
      const delay = backoffPollInterval(intervalMs, query);
      if (
        delay === false ||
        (query.state.status === "error" && Date.now() - query.state.errorUpdatedAt < delay)
      )
        return;
      void queryClient.refetchQueries(
        {
          queryKey: queryKeyRef.current,
          exact: true,
          type: "active",
        },
        { cancelRefetch: false },
      );
    }, intervalMs);
    return () => window.clearInterval(id);
  }, [autoRefresh, intervalMs, queryClient]);

  return (
    <Button
      type="button"
      variant={autoRefresh ? "secondary" : "outline"}
      size="sm"
      onClick={() => setAutoRefresh((v) => !v)}
    >
      <RefreshCwIcon
        data-icon="inline-start"
        className={autoRefresh && fetchingCount > 0 ? "animate-spin" : undefined}
      />
      {label}
    </Button>
  );
}
