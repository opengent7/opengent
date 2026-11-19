import "@testing-library/jest-dom/vitest";

import { cleanup } from "@testing-library/react";
import { afterEach } from "vite-plus/test";

import { initI18n, loadLocale, LOCALES } from "~/i18n";

// 应用按语言下载文案；测试里预先加载全部语言，切换语言与读取文案都不必等待。
await initI18n("zh-CN");
await Promise.all(LOCALES.map(loadLocale));

afterEach(() => {
  cleanup();
  localStorage.clear();
});

// jsdom 没有 matchMedia。
if (!window.matchMedia) {
  window.matchMedia = (query: string) =>
    ({
      matches: false,
      media: query,
      onchange: null,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }) as MediaQueryList;
}
