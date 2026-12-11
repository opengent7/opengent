import { defaultParseSearch, Link } from "@tanstack/react-router";
import { ChevronLeftIcon } from "lucide-react";
import type { ReactNode } from "react";

import { buttonVariants } from "~/components/ui/button";
import { useShellStore } from "~/features/shell/store";
import { cn } from "~/lib/utils";

function resolvePath(to: string, params?: Record<string, string>): string {
  if (!params) return to;
  return to.replace(/\$([a-zA-Z0-9_]+)/g, (_, key: string) =>
    encodeURIComponent(params[key] ?? `$${key}`),
  );
}

type BackLinkProps = {
  to: string;
  params?: Record<string, string>;
  search?: Record<string, unknown>;
  children: ReactNode;
  className?: string;
};

/**
 * 详情页返回列表链接：默认复用用户离开该列表页时保留的筛选 / 分页 query，
 * 避免查看单条详情后返回丢失筛选条件。
 */
export function BackLink({ to, params, search, children, className }: BackLinkProps) {
  const resolved = resolvePath(to, params).replace(/\/$/, "") || "/";
  const savedSearchStr = useShellStore((s) => s.listSearchByPath[resolved]);
  const effectiveSearch =
    search ??
    (savedSearchStr ? (defaultParseSearch(savedSearchStr) as Record<string, unknown>) : undefined);

  return (
    <Link
      to={to as never}
      params={params as never}
      search={effectiveSearch as never}
      className={cn(
        buttonVariants({ variant: "link" }),
        "h-7 w-fit px-0 text-muted-foreground hover:text-foreground hover:no-underline",
        className,
      )}
    >
      <ChevronLeftIcon className="size-4" />
      {children}
    </Link>
  );
}
