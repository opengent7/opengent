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

/** 共享单个 1s 定时器驱动冷却倒计时叶子组件，避免 N 个组件各自创建 setInterval 或触发父树每秒重渲染。 */
export function useSecondTick(): number {
  return useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
}
