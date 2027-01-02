import i18n from "i18next";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import {
  cancelPendingAutoLocale,
  chooseLocale,
  initI18n,
  type Locale,
  onUserLocaleChange,
  setLocale,
} from "~/i18n";

afterEach(() => {
  vi.restoreAllMocks();
});

describe("chooseLocale ordering", () => {
  it("does not notify listeners for a superseded locale across changeLanguage microtasks", async () => {
    await initI18n("zh-CN");

    const origChange = i18n.changeLanguage.bind(i18n);
    let releaseFirst!: () => void;
    let firstStarted!: () => void;
    const firstStartedPromise = new Promise<void>((r) => {
      firstStarted = r;
    });
    let intercepted = false;
    vi.spyOn(i18n, "changeLanguage").mockImplementation(((lng?: string) => {
      if (!intercepted && lng === "en-US") {
        intercepted = true;
        firstStarted();
        return new Promise((resolve) => {
          releaseFirst = () => {
            void origChange(lng).then(resolve);
          };
        }) as ReturnType<typeof i18n.changeLanguage>;
      }
      return origChange(lng);
    }) as typeof i18n.changeLanguage);

    const notified: Locale[] = [];
    const unsubscribe = onUserLocaleChange((l) => notified.push(l));
    try {
      const p1 = chooseLocale("en-US");
      await firstStartedPromise;
      const p2 = chooseLocale("zh-CN");
      releaseFirst();
      await Promise.all([p1, p2]);
      expect(notified).toEqual(["zh-CN"]);
    } finally {
      unsubscribe();
    }
  });

  it("suppresses stale notification when a newer chooseLocale runs in the same microtask queue as changeLanguage resolution", async () => {
    await initI18n("zh-CN");
    const origChange = i18n.changeLanguage.bind(i18n);
    let resolveFirstChange!: (v: Awaited<ReturnType<typeof origChange>>) => void;
    let firstChangeReady!: () => void;
    const firstChangeStarted = new Promise<void>((r) => {
      firstChangeReady = r;
    });
    let intercepted = false;
    vi.spyOn(i18n, "changeLanguage").mockImplementation(((lng?: string) => {
      if (!intercepted && lng === "en-US") {
        intercepted = true;
        firstChangeReady();
        return new Promise((resolve) => {
          resolveFirstChange = resolve;
        }) as ReturnType<typeof i18n.changeLanguage>;
      }
      return origChange(lng);
    }) as typeof i18n.changeLanguage);

    const events: string[] = [];
    const unsubscribe = onUserLocaleChange((l) => events.push(`notify:${l}`));
    try {
      const p1 = chooseLocale("en-US");
      await firstChangeStarted;
      resolveFirstChange(await origChange("en-US"));
      events.push("request:zh-CN");
      const p2 = chooseLocale("zh-CN");
      await Promise.all([p1, p2]);
      expect(events).toEqual(["request:zh-CN", "notify:zh-CN"]);
    } finally {
      unsubscribe();
    }
  });

  it("cancels an in-flight automatic setLocale without cancelling a user-initiated chooseLocale", async () => {
    await initI18n("en-US");
    const origChange = i18n.changeLanguage.bind(i18n);
    let releaseChange!: () => void;
    let changeStarted!: () => void;
    const started = new Promise<void>((r) => {
      changeStarted = r;
    });

    vi.spyOn(i18n, "changeLanguage").mockImplementation(((lng?: string) => {
      if (lng === "zh-CN") {
        changeStarted();
        return new Promise((resolve) => {
          releaseChange = () => {
            void origChange(lng).then(resolve);
          };
        }) as ReturnType<typeof i18n.changeLanguage>;
      }
      return origChange(lng);
    }) as typeof i18n.changeLanguage);

    const autoPromise = setLocale("zh-CN", false);
    await started;
    cancelPendingAutoLocale();
    releaseChange();
    await expect(autoPromise).resolves.toBe(false);

    vi.restoreAllMocks();
    await initI18n("en-US");
    let releaseUser!: () => void;
    let userStarted!: () => void;
    const userStartedPromise = new Promise<void>((r) => {
      userStarted = r;
    });
    const origChange2 = i18n.changeLanguage.bind(i18n);
    vi.spyOn(i18n, "changeLanguage").mockImplementation(((lng?: string) => {
      if (lng === "zh-CN") {
        userStarted();
        return new Promise((resolve) => {
          releaseUser = () => {
            void origChange2(lng).then(resolve);
          };
        }) as ReturnType<typeof i18n.changeLanguage>;
      }
      return origChange2(lng);
    }) as typeof i18n.changeLanguage);

    const userPromise = chooseLocale("zh-CN");
    await userStartedPromise;
    cancelPendingAutoLocale();
    releaseUser();
    await userPromise;
    expect(i18n.language).toBe("zh-CN");
  });
});
