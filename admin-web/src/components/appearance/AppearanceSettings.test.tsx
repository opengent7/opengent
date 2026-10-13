import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it } from "vite-plus/test";

import { AppearanceSettings } from "~/components/appearance/AppearanceSettings";
import { useThemeStore } from "~/stores/theme";
import { ThemeProvider } from "~/theme/ThemeProvider";
import { THEME_STORAGE_KEY } from "~/theme/theme";

function setup() {
  return render(
    <ThemeProvider>
      <AppearanceSettings />
    </ThemeProvider>,
  );
}

describe("AppearanceSettings", () => {
  beforeEach(() => {
    useThemeStore.setState({ mode: "system", color: "zinc", brandColor: undefined });
    document.documentElement.className = "";
    delete document.documentElement.dataset.theme;
  });

  it("switches mode and color theme, applies them to <html> and remembers them", async () => {
    const user = userEvent.setup();
    setup();
    await user.click(screen.getByRole("button", { name: "深色" }));
    await user.click(screen.getByRole("button", { name: "紫色" }));
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    expect(document.documentElement.dataset.theme).toBe("violet");
    expect(JSON.parse(localStorage.getItem(THEME_STORAGE_KEY)!)).toEqual({
      mode: "dark",
      color: "violet",
    });
  });

  it("applies the tenant brand color and falls back when the contrast is too low", () => {
    setup();
    const root = document.documentElement;
    act(() => useThemeStore.getState().setBrandColor("#7c3aed"));
    expect(root.style.getPropertyValue("--primary")).toBe("#7c3aed");
    // 浅黄在浅色背景上对比度不足，回退到主题默认色。
    act(() => useThemeStore.getState().setBrandColor("#fde047"));
    expect(root.style.getPropertyValue("--primary")).toBe("");
  });
});
