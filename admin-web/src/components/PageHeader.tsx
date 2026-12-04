import type { ReactNode } from "react";

import { cn } from "~/lib/utils";

type PageHeaderProps = { title: string; description?: string; actions?: ReactNode };

/** 页面标题区：标题、可选状态说明与主操作（AGENTS.md §4.3）。 */
export function PageHeader({ title, description, actions }: PageHeaderProps) {
  return (
    <header
      className={cn(
        "flex flex-wrap justify-between gap-4",
        description ? "items-start" : "items-center",
      )}
    >
      <div className="flex min-w-0 flex-1 flex-col gap-1.5">
        <h1 className="text-2xl font-bold tracking-tight lg:text-[1.75rem]">{title}</h1>
        {description ? <p className="text-sm text-muted-foreground">{description}</p> : null}
      </div>
      {actions ? <div className="flex shrink-0 items-center gap-2">{actions}</div> : null}
    </header>
  );
}
