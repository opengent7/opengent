import { useEffect, useRef, useState } from "react";

/**
 * URL 同步防抖筛选 hook：
 * - 外部 URL 变化（浏览器后退、点侧边栏、重置筛选）时立即同步本地输入并取消待提交定时器；
 * - 仅在用户输入时防抖提交，提交时 trim，不阻塞输入过程中的空格；
 * - clear() 同步取消定时器并清空 URL 参数，避免旧值在防抖延迟后回写。
 */
export function useSyncedDebouncedFilter(
  urlValue: string | undefined,
  onCommit: (next: string | undefined) => void,
  delayMs = 300,
) {
  const normalizedUrl = urlValue ?? "";
  const [text, setText] = useState(normalizedUrl);
  const [prevUrl, setPrevUrl] = useState(normalizedUrl);
  const [pendingCommit, setPendingCommit] = useState<string | null>(null);
  const [lastCommitted, setLastCommitted] = useState<string | null>(null);
  const onCommitRef = useRef(onCommit);

  if (normalizedUrl !== prevUrl) {
    setPrevUrl(normalizedUrl);
    if (lastCommitted !== null && normalizedUrl === lastCommitted) {
      // 自身刚刚防抖提交的 URL 回流：保留用户在途继续输入的字符与待提交状态。
      setLastCommitted(null);
    } else {
      setLastCommitted(null);
      if (normalizedUrl !== text.trim()) {
        setText(normalizedUrl);
      }
      setPendingCommit(null);
    }
  }

  useEffect(() => {
    onCommitRef.current = onCommit;
  });

  useEffect(() => {
    if (pendingCommit === null) return;
    const target = pendingCommit;
    const id = setTimeout(() => {
      setLastCommitted(target);
      setPendingCommit(null);
      onCommitRef.current(target || undefined);
    }, delayMs);
    return () => clearTimeout(id);
  }, [pendingCommit, delayMs]);

  const onChange = (next: string) => {
    setText(next);
    const committed = next.trim();
    setPendingCommit(committed === normalizedUrl ? null : committed);
  };

  const clear = () => {
    setPendingCommit(null);
    setText("");
    if (normalizedUrl !== "") {
      setLastCommitted("");
      onCommitRef.current(undefined);
    }
  };

  return { text, onChange, clear };
}
