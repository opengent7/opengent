import type { CustomImageBuild, RuntimeVersion } from "~/features/custom-images/api";

export type RevisionTarget = {
  runtimeVersionId: string;
  runtime: string;
  isDefault: boolean;
  platform?: CustomImageBuild["platform"];
  latest?: CustomImageBuild;
  succeeded?: CustomImageBuild;
};

/** 按已发布 Runtime × 架构汇总修订构建（假设 builds 按新到旧排序）；无构建的 Runtime 仍保留占位行。 */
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
