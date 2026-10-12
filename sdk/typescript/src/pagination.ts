/** 一页结果（游标分页，AGENTS.md §3.3）。 */
export type Page<T> = { items: T[]; next_page_token?: string };

/**
 * 逐项遍历游标分页的列表接口，自动跟随 next_page_token。
 *
 * ```ts
 * for await (const inst of paginate((page_token) => client.instances.list({ query: { page_token, scope: "tenant" } }))) { … }
 * ```
 */
export async function* paginate<T>(
  fetchPage: (pageToken: string | undefined) => Promise<Page<T>>,
): AsyncGenerator<T, void, undefined> {
  let token: string | undefined;
  do {
    const page = await fetchPage(token);
    yield* page.items;
    token = page.next_page_token || undefined;
  } while (token);
}

/** 读取全部分页结果到数组（数据量大时用 paginate 逐项处理）。 */
export async function collect<T>(
  fetchPage: (pageToken: string | undefined) => Promise<Page<T>>,
): Promise<T[]> {
  const out: T[] = [];
  for await (const item of paginate(fetchPage)) out.push(item);
  return out;
}
