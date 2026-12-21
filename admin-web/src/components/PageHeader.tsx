import type { ReactNode } from "react";

type PageHeaderProps = { title: string; actions?: ReactNode };

export function PageHeader({ title, actions }: PageHeaderProps) {
  return (
    <header className="flex min-h-8 flex-wrap items-center justify-between gap-4">
      <div className="flex min-w-0 flex-1 flex-col">
        <h1 className="text-xl font-medium tracking-tight text-foreground">{title}</h1>
      </div>
      {actions ? (
        <div className="flex max-w-full flex-wrap items-center gap-2">{actions}</div>
      ) : null}
    </header>
  );
}
