import { QueryClient } from "@tanstack/react-query";
import { describe, expect, it } from "vite-plus/test";

import { dashboardKeys } from "~/features/dashboard/api";
import { instanceKeys } from "~/features/instances/api";
import { invalidateInstanceViews } from "~/features/instances/useInstanceAction";

describe("invalidateInstanceViews", () => {
  it("invalidates instance pages and the dashboard card without invalidating usage", async () => {
    const queryClient = new QueryClient();
    const listKey = instanceKeys.list("acme", {});
    const detailKey = instanceKeys.detail("acme", "ins_1");
    const dashboardKey = dashboardKeys.instances("acme");
    const usageKey = dashboardKeys.usage("acme", "Asia/Shanghai");
    for (const key of [listKey, detailKey, dashboardKey, usageKey]) {
      queryClient.setQueryData(key, {});
    }

    await invalidateInstanceViews(queryClient, "acme");

    expect(queryClient.getQueryState(listKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(detailKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(dashboardKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(usageKey)?.isInvalidated).toBe(false);
  });
});
