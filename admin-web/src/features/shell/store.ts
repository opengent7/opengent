import { create } from "zustand";

type ShellState = {
  commandOpen: boolean;
  lastConsolePath: string | null;
  setCommandOpen: (open: boolean) => void;
  setLastConsolePath: (path: string) => void;
};

export const useShellStore = create<ShellState>((set) => ({
  commandOpen: false,
  lastConsolePath: null,
  setCommandOpen: (commandOpen) => set({ commandOpen }),
  setLastConsolePath: (lastConsolePath) => set({ lastConsolePath }),
}));
