import { useEffect, useState } from "react";

/** 输入停顿 delay 毫秒后才更新的值（跨租户查询每次都写审计，搜索框不逐字请求）。 */
export function useDebouncedValue<T>(value: T, delay = 300): T {
  const [debounced, setDebounced] = useState(value);
  useEffect(() => {
    const id = setTimeout(() => setDebounced(value), delay);
    return () => clearTimeout(id);
  }, [value, delay]);
  return debounced;
}
