import type { CustomImageBuild, RuntimeVersion } from "~/features/custom-images/api";

const runtimeCollator = new Intl.Collator(undefined, { numeric: true });
const platformCollator = new Intl.Collator(undefined);

export type RevisionTarget = {
  runtimeVersionId: string;
  runtime: string;
  isDefault: boolean;
  platform?: CustomImageBuild["platform"];
  latest?: CustomImageBuild;
  succeeded?: CustomImageBuild;
};

export function revisionTargets(
  builds: readonly CustomImageBuild[],
  revision: number,
  runtimes: readonly Pick<RuntimeVersion, "id" | "version" | "is_default">[],
): RevisionTarget[] {
  const runtimeById = new Map<string, Pick<RuntimeVersion, "id" | "version" | "is_default">>();
  for (const r of runtimes) {
    if (!runtimeById.has(r.id)) runtimeById.set(r.id, r);
  }
  const groups = new Map<string, RevisionTarget>();
  const seenRuntimeIds = new Set<string>();
  for (const b of builds) {
    if (b.revision !== revision) continue;
    const rt = runtimeById.get(b.runtime_version_id);
    if (!rt) continue;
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
      seenRuntimeIds.add(b.runtime_version_id);
    }
    if (!g.succeeded && b.status === "succeeded") g.succeeded = b;
  }
  const out = [...groups.values()];
  for (const r of runtimes) {
    if (!seenRuntimeIds.has(r.id)) {
      seenRuntimeIds.add(r.id);
      out.push({ runtimeVersionId: r.id, runtime: r.version, isDefault: r.is_default });
    }
  }
  return out.toSorted(
    (a, b) =>
      Number(b.isDefault) - Number(a.isDefault) ||
      runtimeCollator.compare(b.runtime, a.runtime) ||
      platformCollator.compare(a.platform ?? "", b.platform ?? ""),
  );
}
