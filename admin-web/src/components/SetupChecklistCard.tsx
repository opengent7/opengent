import { CheckCircle2Icon, CircleAlertIcon } from "~/components/icons";
import type { ReactNode } from "react";

import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";

export type SetupChecklistItem = {
  key: string;
  done: boolean;
  title: string;
  description: string;
  action?: ReactNode;
};

type SetupChecklistCardProps = {
  title: string;
  description: string;
  items: readonly SetupChecklistItem[];
  footer?: ReactNode;
};

export function SetupChecklistCard({ title, description, items, footer }: SetupChecklistCardProps) {
  return (
    <Card>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
        <CardDescription>{description}</CardDescription>
      </CardHeader>
      <CardContent>
        <ul className="divide-y divide-border text-xs">
          {items.map((item) => (
            <li
              key={item.key}
              className="flex items-center justify-between gap-4 py-2.5 first:pt-0 last:pb-0"
            >
              <div className="flex min-w-0 items-start gap-2.5">
                {item.done ? (
                  <CheckCircle2Icon className="mt-0.5 size-4 shrink-0 text-success-foreground" />
                ) : (
                  <CircleAlertIcon className="mt-0.5 size-4 shrink-0 text-warning-foreground" />
                )}
                <div className="min-w-0">
                  <p
                    className={
                      item.done ? "font-medium text-muted-foreground line-through" : "font-medium"
                    }
                  >
                    {item.title}
                  </p>
                  <p className="text-muted-foreground">{item.description}</p>
                </div>
              </div>
              {item.done ? null : item.action}
            </li>
          ))}
        </ul>
        {footer}
      </CardContent>
    </Card>
  );
}
