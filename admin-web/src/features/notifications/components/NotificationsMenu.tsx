import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { BellIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Empty, EmptyDescription, EmptyHeader } from "~/components/ui/empty";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { ScrollArea } from "~/components/ui/scroll-area";
import { Skeleton } from "~/components/ui/skeleton";
import { meKeys } from "~/features/auth/api";
import { notificationsQuery } from "~/features/notifications/api";
import { cn } from "~/lib/utils";
import { formatRelative } from "~/lib/format";

/** 顶栏通知：未读数角标、最近 20 条、点击标为已读、全部标为已读。 */
export function NotificationsMenu() {
  const { t } = useTranslation("shell");
  const queryClient = useQueryClient();
  const query = useQuery(notificationsQuery());
  const invalidate = () => queryClient.invalidateQueries({ queryKey: meKeys.notifications() });
  const markRead = useMutation({
    mutationFn: (id: string) => api.me.markNotificationRead({ path: { notification: id } }),
    onSuccess: invalidate,
  });
  const markAll = useMutation({
    mutationFn: () => api.me.markAllNotificationsRead(),
    onSuccess: invalidate,
  });
  const unread = query.data?.unread_count ?? 0;

  return (
    <Popover>
      <PopoverTrigger
        render={
          <Button
            variant="ghost"
            size="icon"
            className="relative"
            aria-label={t("notifications.open", { count: unread })}
          />
        }
      >
        <BellIcon />
        {unread > 0 ? (
          <span className="absolute top-0.5 right-0.5 flex h-3.5 min-w-3.5 items-center justify-center rounded-full bg-primary px-0.5 text-[0.5625rem] font-semibold text-primary-foreground tabular-nums">
            {unread > 99 ? "99+" : unread}
          </span>
        ) : null}
      </PopoverTrigger>
      <PopoverContent align="end" className="w-80 gap-0 p-0">
        <div className="flex items-center justify-between border-b px-3 py-2">
          <span className="text-sm font-medium">{t("notifications.title")}</span>
          <Button
            variant="ghost"
            size="sm"
            disabled={unread === 0 || markAll.isPending}
            onClick={() => markAll.mutate()}
          >
            {t("notifications.markAllRead")}
          </Button>
        </div>
        {query.isPending ? (
          <div className="flex flex-col gap-2 p-3">
            <Skeleton className="h-10" />
            <Skeleton className="h-10" />
            <Skeleton className="h-10" />
          </div>
        ) : query.isError ? (
          <div className="p-3">
            <ErrorAlert error={query.error} title={t("notifications.error")} />
          </div>
        ) : query.data.items.length === 0 ? (
          <Empty className="py-8">
            <EmptyHeader>
              <EmptyDescription>{t("notifications.empty")}</EmptyDescription>
            </EmptyHeader>
          </Empty>
        ) : (
          <ScrollArea className="max-h-96">
            <ul className="flex flex-col">
              {query.data.items.map((n) => (
                <li key={n.id}>
                  <button
                    type="button"
                    className={cn(
                      "flex w-full flex-col gap-0.5 border-b px-3 py-2 text-left last:border-b-0 hover:bg-muted",
                      !n.read_at && "bg-muted/50",
                    )}
                    onClick={() => {
                      if (!n.read_at) markRead.mutate(n.id);
                    }}
                  >
                    <span className="flex items-center gap-2 text-xs font-medium">
                      {!n.read_at ? (
                        <span className="size-1.5 shrink-0 rounded-full bg-primary" aria-hidden />
                      ) : null}
                      <span className="flex-1 truncate">{n.title}</span>
                      <span className="shrink-0 font-normal text-muted-foreground">
                        {formatRelative(n.created_at)}
                      </span>
                    </span>
                    <span className="line-clamp-2 text-xs text-muted-foreground">{n.body}</span>
                  </button>
                </li>
              ))}
            </ul>
          </ScrollArea>
        )}
      </PopoverContent>
    </Popover>
  );
}
