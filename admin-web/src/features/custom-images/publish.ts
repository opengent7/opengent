import type { CustomImageBuild, RuntimeVersion } from "~/features/custom-images/api";

/** 一个修订在某个 Runtime 版本与架构上的构建情况。 */
export type RevisionTarget = {
  runtimeVersionId: string;
  runtime: string;
  isDefault: boolean;
  /** 没有任何构建时为空。 */
  platform?: CustomImageBuild["platform"];
  /** 最近一次构建（新的在前的第一条）。 */
  latest?: CustomImageBuild;
  /** 最近一次成功的构建（可用于发布与实例）。 */
  succeeded?: CustomImageBuild;
};

/**
 * 修订在各个已发布 Runtime 版本 / 架构上的构建（plan-custom-images.md 第九节"各 Runtime 版本上的构建状态"）。`builds` 是
 * 新的在前的最近构建；`runtimes` 是已发布的 Runtime 版本（发布只认这些版本上的构建，其余版本上的构建不列出）。默认版本在前；没有构建的 Runtime 版本也列出一行（未构建）。
 * 重新扫描的构建与源构建产物相同，同样算作该组合上的构建。
 */
export function revisionTargets(
  builds: readonly CustomImageBuild[],
  revision: number,
  runtimes: readonly Pick<RuntimeVersion, "id" | "version" | "is_default">[],
): RevisionTarget[] {
  const groups = new Map<string, RevisionTarget>();
  for (const b of builds) {
    const rt = runtimes.find((r) => r.id === b.runtime_version_id);
    if (b.revision !== revision || !rt) continue;
    const key = `${b.runtime_version_id}\u0000${b.platform}`;
    let g = groups.get(key);
    if (!g) {
      g = {
        runtimeVersionId: b.runtime_version_id,
        runtime: rt.version,
        isDefault: rt.is_default,
        platform: b.platform,
        latest: b,
      };
      groups.set(key, g);
    }
    if (!g.succeeded && b.status === "succeeded") g.succeeded = b;
  }
  const out = [...groups.values()];
  for (const r of runtimes) {
    if (!out.some((g) => g.runtimeVersionId === r.id)) {
      out.push({ runtimeVersionId: r.id, runtime: r.version, isDefault: r.is_default });
    }
  }
  return out.toSorted(
    (a, b) =>
      Number(b.isDefault) - Number(a.isDefault) ||
      b.runtime.localeCompare(a.runtime, undefined, { numeric: true }) ||
      (a.platform ?? "").localeCompare(b.platform ?? ""),
  );
}
