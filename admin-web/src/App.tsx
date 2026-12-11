import { QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { useEffect, useState } from "react";

import { setSessionExpiredHandler } from "~/api/client";
import { createQueryClient } from "~/api/queryClient";
import { Toaster } from "~/components/ui/toast";
import { TooltipProvider } from "~/components/ui/tooltip";
import { createAppRouter } from "~/router";
import { ThemeProvider } from "~/theme/ThemeProvider";

export function App() {
  const [queryClient] = useState(createQueryClient);
  const [router] = useState(() => createAppRouter(queryClient));

  useEffect(() => {
    setSessionExpiredHandler(() => {
      const { href } = router.state.location;
      // 仅在受保护的控制台路由（/_app）内会话失效时跳回登录页，避免干扰 /sso/verify、/invite 等公开流程。
      const inApp = router.state.matches.some((m) => m.routeId === "/_app");
      if (!inApp) return;
      queryClient.clear();
      void router.navigate({
        to: "/login",
        search: { redirect: href },
        replace: true,
      });
    });
    return () => setSessionExpiredHandler(undefined);
  }, [queryClient, router]);

  return (
    <ThemeProvider>
      <QueryClientProvider client={queryClient}>
        <TooltipProvider>
          <Toaster>
            <RouterProvider router={router} />
          </Toaster>
        </TooltipProvider>
      </QueryClientProvider>
    </ThemeProvider>
  );
}
