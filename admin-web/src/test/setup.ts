import "@testing-library/jest-dom/vitest";

import { cleanup } from "@testing-library/react";
import { afterEach } from "vite-plus/test";

import { initI18n } from "~/i18n";

initI18n("zh-CN");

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
