import { useEffect, useRef, useState } from "react";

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
  const effectiveValue = lastCommitted ?? normalizedUrl;

  if (normalizedUrl !== prevUrl) {
    setPrevUrl(normalizedUrl);
    if (lastCommitted !== null && normalizedUrl === lastCommitted) {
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
    setPendingCommit(committed === effectiveValue ? null : committed);
  };

  const resetDraft = () => {
    setPendingCommit(null);
    setText("");
  };

  const clear = () => {
    resetDraft();
    if (effectiveValue !== "") {
      setLastCommitted("");
      onCommitRef.current(undefined);
    }
  };

  return { text, onChange, clear, resetDraft };
}
