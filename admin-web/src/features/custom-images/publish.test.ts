import { describe, expect, it } from "vite-plus/test";

import type { CustomImageBuild, RuntimeVersion } from "~/features/custom-images/api";
import { revisionTargets } from "~/features/custom-images/publish";

type RuntimeStub = Pick<RuntimeVersion, "id" | "version" | "is_default">;

const NOW = "2026-10-23T08:00:00Z";

function makeBuild(over: Partial<CustomImageBuild>): CustomImageBuild {
  return {
    id: "cib_1",
    custom_image_id: "cim_1",
    revision: 1,
    runtime_version_id: "rtv_1",
    base_image_ref: "registry.example.com/opengent/runtime@sha256:aa",
    platform: "linux/amd64",
    trigger: "manual",
    status: "succeeded",
    error_code: "",
    error: "",
    image_ref: "registry.example.com/t/img@sha256:bb",
    added_bytes: 1024,
    scan_status: "passed",
    scan_summary: {},
    verification_status: "skipped",
    stripped_files: [],
    log_bytes: 0,
    log_truncated: false,
    created_at: NOW,
    updated_at: NOW,
    ...over,
  };
}

describe("revisionTargets", () => {
  it("sorts default runtime first, then numeric version descending, then platform ascending", () => {
    const runtimes: RuntimeStub[] = [
      { id: "rt_9", version: "rt-1.9.0", is_default: false },
      { id: "rt_10", version: "rt-1.10.0", is_default: false },
      { id: "rt_4", version: "rt-1.4.0", is_default: true },
      { id: "rt_20", version: "rt-2.0.0", is_default: false },
    ];
    const builds: CustomImageBuild[] = [
      makeBuild({ id: "b_arm", runtime_version_id: "rt_10", platform: "linux/arm64" }),
      makeBuild({ id: "b_amd", runtime_version_id: "rt_10", platform: "linux/amd64" }),
      makeBuild({ id: "b_def_arm", runtime_version_id: "rt_4", platform: "linux/arm64" }),
      makeBuild({ id: "b_def_amd", runtime_version_id: "rt_4", platform: "linux/amd64" }),
    ];

    const targets = revisionTargets(builds, 1, runtimes);
    expect(targets.map((t) => `${t.runtime}:${t.platform ?? "none"}`)).toEqual([
      "rt-1.4.0:linux/amd64",
      "rt-1.4.0:linux/arm64",
      "rt-2.0.0:none",
      "rt-1.10.0:linux/amd64",
      "rt-1.10.0:linux/arm64",
      "rt-1.9.0:none",
    ]);
  });

  it("tracks first build as latest, first succeeded build as succeeded, and ignores other revisions or unknown runtimes", () => {
    const runtimes: RuntimeStub[] = [
      { id: "rt_1", version: "rt-1.0.0", is_default: true },
      { id: "rt_2", version: "rt-1.1.0", is_default: false },
    ];
    const builds: CustomImageBuild[] = [
      makeBuild({ id: "b_other_rev", revision: 2, runtime_version_id: "rt_1" }),
      makeBuild({ id: "b_unknown_rt", revision: 1, runtime_version_id: "rt_missing" }),
      makeBuild({ id: "b_fail", revision: 1, runtime_version_id: "rt_1", status: "failed" }),
      makeBuild({ id: "b_ok_1", revision: 1, runtime_version_id: "rt_1", status: "succeeded" }),
      makeBuild({ id: "b_ok_2", revision: 1, runtime_version_id: "rt_1", status: "succeeded" }),
    ];

    const targets = revisionTargets(builds, 1, runtimes);
    expect(targets).toHaveLength(2);
    expect(targets[0]).toMatchObject({
      runtimeVersionId: "rt_1",
      runtime: "rt-1.0.0",
      isDefault: true,
      platform: "linux/amd64",
    });
    expect(targets[0]!.latest?.id).toBe("b_fail");
    expect(targets[0]!.succeeded?.id).toBe("b_ok_1");
    expect(targets[1]).toEqual({
      runtimeVersionId: "rt_2",
      runtime: "rt-1.1.0",
      isDefault: false,
    });
  });

  it("preserves first-match semantics when duplicate runtime IDs appear", () => {
    const runtimes: RuntimeStub[] = [
      { id: "rt_dup", version: "rt-1.0.0", is_default: true },
      { id: "rt_dup", version: "rt-9.9.9", is_default: false },
      { id: "rt_empty", version: "rt-2.0.0", is_default: false },
      { id: "rt_empty", version: "rt-2.1.0", is_default: false },
    ];
    const builds: CustomImageBuild[] = [
      makeBuild({ id: "b_1", runtime_version_id: "rt_dup", platform: "linux/amd64" }),
    ];

    const targets = revisionTargets(builds, 1, runtimes);
    expect(targets.map((t) => `${t.runtimeVersionId}:${t.runtime}`)).toEqual([
      "rt_dup:rt-1.0.0",
      "rt_empty:rt-2.0.0",
    ]);
  });

  it("handles empty builds and runtimes cleanly", () => {
    expect(revisionTargets([], 1, [])).toEqual([]);
  });
});
