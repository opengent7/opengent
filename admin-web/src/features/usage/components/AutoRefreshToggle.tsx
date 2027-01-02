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
    let id: number | null = null;
    const isHidden = () =>
      typeof document !== "undefined" &&
      (document.hidden === true || document.visibilityState === "hidden");
    const isOffline = () => typeof navigator !== "undefined" && navigator.onLine === false;
    const isPaused = () => isHidden() || isOffline();

    const stop = () => {
      if (id !== null) {
        window.clearInterval(id);
        id = null;
      }
    };

    const tick = () => {
      if (isPaused()) {
        stop();
        return;
      }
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
    };

    const start = () => {
      if (id !== null || isPaused()) return;
      id = window.setInterval(tick, intervalMs);
    };

    const onAvailabilityChange = () => {
      if (isPaused()) {
        stop();
      } else {
        start();
      }
    };

    start();
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onAvailabilityChange);
    }
    if (typeof window !== "undefined") {
      window.addEventListener("online", onAvailabilityChange);
      window.addEventListener("offline", onAvailabilityChange);
    }
    return () => {
      stop();
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onAvailabilityChange);
      }
      if (typeof window !== "undefined") {
        window.removeEventListener("online", onAvailabilityChange);
        window.removeEventListener("offline", onAvailabilityChange);
      }
    };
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
