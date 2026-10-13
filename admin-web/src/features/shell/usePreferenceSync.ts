import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { api } from "~/api/client";
import { meKeys } from "~/features/auth/api";
import { useMe } from "~/features/shell/context";
import { i18n, isLocale, onUserLocaleChange, setLocale } from "~/i18n";
import { useThemeStore } from "~/stores/theme";

/**
 * 登录后偏好以账号为准、多设备同步（需求文档 §10.4）：进入壳层时应用账号中的主题与语言，之后用户在界面上的修改写回账号。
 * 写回失败不影响本机生效。
 */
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
    const save = (body: Parameters<typeof api.me.update>[0]) =>
      api.me
        .update(body)
        .then((next) => queryClient.setQueryData(meKeys.me(), next))
        .catch(() => undefined);
    const unsubTheme = useThemeStore.subscribe((s, prev) => {
      if (s.mode !== prev.mode || s.color !== prev.color) {
        void save({ body: { preferences: { theme: s.mode, color_theme: s.color } } });
      }
    });
    const unsubLocale = onUserLocaleChange((l) => void save({ body: { locale: l } }));
    return () => {
      unsubTheme();
      unsubLocale();
    };
  }, [queryClient]);
}
