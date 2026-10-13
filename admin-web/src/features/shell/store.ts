import { create } from "zustand";

type ShellState = {
  commandOpen: boolean;
  appearanceOpen: boolean;
  setCommandOpen: (open: boolean) => void;
  setAppearanceOpen: (open: boolean) => void;
};

/** 壳层的 UI 状态：命令面板与外观设置对话框（顶栏按钮、快捷键与命令面板都能打开）。 */
export const useShellStore = create<ShellState>((set) => ({
  commandOpen: false,
  appearanceOpen: false,
  setCommandOpen: (commandOpen) => set({ commandOpen }),
  setAppearanceOpen: (appearanceOpen) => set({ appearanceOpen }),
}));
