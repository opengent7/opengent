import { QueryClient } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { createSessionChangedHandler } from "~/App";
import { meQuery } from "~/features/auth/api";
import { useShellStore } from "~/features/shell/store";

function setDocumentHidden(hidden: boolean): void {
  Object.defineProperty(document, "hidden", { value: hidden, configurable: true });
  Object.defineProperty(document, "visibilityState", {
    value: hidden ? "hidden" : "visible",
    configurable: true,
  });
  document.dispatchEvent(new Event("visibilitychange"));
}

afterEach(() => {
  setDocumentHidden(false);
  vi.restoreAllMocks();
});

describe("createSessionChangedHandler", () => {
  it("clears session & cache immediately and defers reload while document is hidden until visible", () => {
    const qc = new QueryClient();
    qc.setQueryData(meQuery().queryKey, {
      user: {
        id: "usr_a",
        email: "a@acme.test",
        name: "A",
        is_super_admin: false,
        must_change_password: false,
      },
      tenants: [],
    });
    useShellStore.getState().setActiveUserId("usr_a");
    useShellStore.getState().setLastConsolePath("/t/acme/instances");
    api.session.accessToken = "tok_secret";

    setDocumentHidden(true);
    const reload = vi.fn();
    const ac = new AbortController();
    const onChanged = createSessionChangedHandler(qc, reload, ac.signal);

    onChanged();
    onChanged();

    expect(api.session.accessToken).toBeUndefined();
    expect(qc.getQueryData(meQuery().queryKey)).toBeUndefined();
    expect(useShellStore.getState().activeUserId).toBeNull();
    expect(useShellStore.getState().lastConsolePath).toBeNull();
    expect(reload).not.toHaveBeenCalled();

    setDocumentHidden(false);
    expect(reload).toHaveBeenCalledOnce();

    setDocumentHidden(true);
    setDocumentHidden(false);
    expect(reload).toHaveBeenCalledOnce();
    ac.abort();
  });

  it("cleans up deferred reload listener if aborted before tab becomes visible", () => {
    const qc = new QueryClient();
    setDocumentHidden(true);
    const reload = vi.fn();
    const ac = new AbortController();
    const onChanged = createSessionChangedHandler(qc, reload, ac.signal);

    onChanged();
    ac.abort();
    setDocumentHidden(false);

    expect(reload).not.toHaveBeenCalled();
  });
});
