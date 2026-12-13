import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { api } from "~/api/client";
import { meKeys } from "~/features/auth/api";
import { getSessionEpoch } from "~/features/auth/session";
import { useMe } from "~/features/shell/context";
import { i18n, isLocale, onUserLocaleChange, setLocale } from "~/i18n";
import { useThemeStore } from "~/stores/theme";

export function usePreferenceSync(): void {
  const me = useMe();
  const queryClient = useQueryClient();
  const userID = me.user.id;
  const prefs = me.user.preferences;
  const locale = me.user.locale;

  // 每个用户只应用一次（先于下面的订阅注册，不会触发写回）；之后账号数据的刷新不覆盖本次会话中的修改。
  const appliedFor = useRef<string | null>(null);
  useEffect(() => {
    if (appliedFor.current === userID) return;
    appliedFor.current = userID;
    if (prefs && (prefs.theme || prefs.color_theme)) {
      useThemeStore.getState().setPreference({
        mode: prefs.theme ?? "system",
        color: prefs.color_theme ?? "zinc",
      });
    }
    if (locale && isLocale(locale) && locale !== i18n.language) void setLocale(locale);
  }, [userID, prefs, locale]);

  useEffect(() => {
    let active = true;
    const save = (body: Parameters<typeof api.me.update>[0]) => {
      const epoch = getSessionEpoch();
      return api.me
        .update(body)
        .then((next) => {
          if (!active || getSessionEpoch() !== epoch || next.user.id !== userID) return;
          queryClient.setQueryData(meKeys.me(), next);
        })
        .catch(() => undefined);
    };
    const unsubTheme = useThemeStore.subscribe((s, prev) => {
      if (s.mode !== prev.mode || s.color !== prev.color) {
        void save({ body: { preferences: { theme: s.mode, color_theme: s.color } } });
      }
    });
    const unsubLocale = onUserLocaleChange((l) => void save({ body: { locale: l } }));
    return () => {
      active = false;
      unsubTheme();
      unsubLocale();
    };
  }, [queryClient, userID]);
}
