import { create } from "zustand";

type ShellState = {
  commandOpen: boolean;
  appearanceOpen: boolean;
  setCommandOpen: (open: boolean) => void;
  setAppearanceOpen: (open: boolean) => void;
};

export const useShellStore = create<ShellState>((set) => ({
  commandOpen: false,
  appearanceOpen: false,
  setCommandOpen: (commandOpen) => set({ commandOpen }),
  setAppearanceOpen: (appearanceOpen) => set({ appearanceOpen }),
}));
