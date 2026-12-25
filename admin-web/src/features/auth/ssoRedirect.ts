import { useLayoutEffect } from "react";

import { toast } from "~/components/ui/toast";
import {
  consumeUnconfirmedPreviousLogoutNotice,
  stripSSOReturnNonce,
} from "~/features/auth/crossTab";
import { hasUnsafeReturnCharacter } from "~/features/auth/redirect";

export function useStripLocationHash() {
  useLayoutEffect(() => {
    if (window.location.hash) {
      window.history.replaceState(
        window.history.state,
        "",
        `${window.location.pathname}${window.location.search}`,
      );
    }
  }, []);
}

export function safeOIDCReturnTo(returnTo: string): string {
  return returnTo.length <= 1024 &&
    returnTo.startsWith("/") &&
    !returnTo.startsWith("//") &&
    !hasUnsafeReturnCharacter(returnTo)
    ? returnTo
    : "/";
}

type NavigateFn = (opts: {
  to: "/change-password" | "/";
  search?: { redirect?: string };
}) => Promise<void> | void;

export async function completeSSORedirect({
  mustChangePassword,
  returnTo,
  navigate,
  unconfirmedLogoutTitle,
}: {
  mustChangePassword: boolean;
  returnTo: string;
  navigate: NavigateFn;
  unconfirmedLogoutTitle: string;
}) {
  if (consumeUnconfirmedPreviousLogoutNotice()) {
    toast.add({
      type: "warning",
      title: unconfirmedLogoutTitle,
    });
  }
  const destination = stripSSOReturnNonce(safeOIDCReturnTo(returnTo));
  const adminRoutePath =
    destination === "/admin" || destination.startsWith("/admin/")
      ? destination.slice("/admin".length) || "/"
      : undefined;
  if (mustChangePassword) {
    await navigate({
      to: "/change-password",
      search: adminRoutePath && adminRoutePath !== "/" ? { redirect: adminRoutePath } : {},
    });
    return;
  }
  if (adminRoutePath !== undefined) {
    await navigate({ to: adminRoutePath as "/" });
    return;
  }
  window.location.assign(destination);
}
