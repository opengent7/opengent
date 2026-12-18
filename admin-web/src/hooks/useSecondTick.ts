import { useSyncExternalStore } from "react";

const listeners = new Set<() => void>();
let currentNow = Date.now();
let timerId: ReturnType<typeof setInterval> | null = null;

function subscribe(listener: () => void): () => void {
  if (listeners.size === 0) {
    currentNow = Date.now();
    timerId = setInterval(() => {
      currentNow = Date.now();
      for (const cb of listeners) cb();
    }, 1_000);
  }
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0 && timerId !== null) {
      clearInterval(timerId);
      timerId = null;
    }
  };
}

function getSnapshot(): number {
  return currentNow;
}

export function useSecondTick(): number {
  return useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
}
