import { type ReactNode, useEffect, useSyncExternalStore } from "react";

import { useThemeStore } from "~/stores/theme";
import { applyBrand, brandColors } from "~/theme/brand";
import { applyTheme, resolveDark } from "~/theme/theme";

const DARK_QUERY = "(prefers-color-scheme: dark)";

function subscribePrefersDark(onChange: () => void) {
  const mq = window.matchMedia(DARK_QUERY);
  mq.addEventListener("change", onChange);
  return () => mq.removeEventListener("change", onChange);
}

function usePrefersDark(): boolean {
  return useSyncExternalStore(
    subscribePrefersDark,
    () => window.matchMedia(DARK_QUERY).matches,
    () => false,
  );
}

type ThemeProviderProps = { children: ReactNode };

/** 把主题偏好与租户品牌主色同步到 <html>。首屏由 index.html 的内联脚本设置，这里负责之后的变化。 */
export function ThemeProvider({ children }: ThemeProviderProps) {
  const mode = useThemeStore((s) => s.mode);
  const color = useThemeStore((s) => s.color);
  const brandColor = useThemeStore((s) => s.brandColor);
  const prefersDark = usePrefersDark();

  useEffect(() => {
    const root = document.documentElement;
    applyTheme(root, { mode, color }, prefersDark);
    applyBrand(root, brandColors(brandColor, resolveDark(mode, prefersDark)));
  }, [mode, color, brandColor, prefersDark]);

  return children;
}
