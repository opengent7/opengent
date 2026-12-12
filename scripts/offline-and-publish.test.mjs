import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";

const root = join(dirname(new URL(import.meta.url).pathname), "..");

test("build-offline-bundle includes all default non-profiled compose images (including mailpit)", () => {
  const defaultImgs = execFileSync("bash", ["scripts/build-offline-bundle.sh", "--list-third-party"], {
    cwd: root,
    encoding: "utf8",
  })
    .trim()
    .split("\n")
    .filter(Boolean);

  assert.ok(defaultImgs.some((i) => i.startsWith("postgres:")), `missing postgres in ${defaultImgs}`);
  assert.ok(defaultImgs.some((i) => i.includes("mailpit")), `missing mailpit in ${defaultImgs}`);
  assert.ok(defaultImgs.some((i) => i.startsWith("registry:")), `missing registry in ${defaultImgs}`);
  assert.ok(!defaultImgs.some((i) => i.includes("sub2api")), `unexpected optional sub2api in default list`);
  assert.ok(!defaultImgs.some((i) => i.includes("silo")), `unexpected optional silo in default list`);

  const allImgs = execFileSync(
    "bash",
    ["scripts/build-offline-bundle.sh", "--include-optional", "--list-third-party"],
    { cwd: root, encoding: "utf8" },
  )
    .trim()
    .split("\n")
    .filter(Boolean);

  assert.ok(allImgs.some((i) => i.includes("sub2api")), "missing sub2api with --include-optional");
  assert.ok(allImgs.some((i) => i.includes("silo")), "missing silo with --include-optional");
  assert.ok(allImgs.some((i) => i.includes("valkey")), "missing valkey with --include-optional");
});

test("offline install.sh render-values remaps all Helm third-party and runtime images", () => {
  const work = mkdtempSync(join(tmpdir(), "og-offline-values-"));
  try {
    const manifest = {
      version: "v0.1.15",
      third_party_images: [
        "postgres:18-alpine",
        "axllent/mailpit:v1.27",
        "registry:3@sha256:01cd312e67026f06f5d89c3e133a4a9adc7cb9eeb9b1194e0b2954dfd770efd2",
        "pgsty/silo:RELEASE.2026-10-15T00-00-00Z@sha256:aaac6bce13eb99316b3c88bd20143fc3c38ab607585256a411a095c44ee57f62",
        "weishaw/sub2api:0.2.16@sha256:799e9b4ee9e3164f13fe74f4df93022048cb902eda533b98fe5751c883eb1a7c",
        "valkey/valkey:8.1-alpine@sha256:081c2f5cb575efc901aa80ff9cdbd1ec6a301682fd35e1ebb4b0990a4a4a8507",
      ],
    };
    writeFileSync(join(work, "manifest.json"), JSON.stringify(manifest));
    const scriptCopy = join(work, "install.sh");
    writeFileSync(scriptCopy, readFileSync(join(root, "deploy/offline/install.sh"), "utf8"), { mode: 0o755 });
    const outFile = join(work, "values-offline.yaml");

    execFileSync(
      "bash",
      [
        scriptCopy,
        "render-values",
        "--registry",
        "harbor.internal/opengent",
        "--runtime-ref",
        "harbor.internal/opengent/runtime@sha256:" + "a".repeat(64),
        "--values-out",
        outFile,
      ],
      { cwd: work, encoding: "utf8" },
    );

    const yaml = readFileSync(outFile, "utf8");
    assert.match(yaml, /registry:\s+harbor\.internal\/opengent/);
    assert.match(yaml, /postgresql:\n\s+image:\s+harbor\.internal\/opengent\/third-party\/postgres:18-alpine/);
    assert.match(yaml, /registry:\n\s+image:\s+harbor\.internal\/opengent\/third-party\/registry:3/);
    assert.match(yaml, /silo:\n\s+image:\s+harbor\.internal\/opengent\/third-party\/silo:RELEASE/);
    assert.match(yaml, /sub2api:\n\s+image:\s+harbor\.internal\/opengent\/third-party\/sub2api:0\.2\.16/);
    assert.match(yaml, /redisImage:\s+harbor\.internal\/opengent\/third-party\/valkey:8\.1-alpine/);
    assert.match(yaml, /bootstrapImageRef:\s+"harbor\.internal\/opengent\/runtime@sha256:a{64}"/);

    // If helm is installed, also render the real chart and verify every rendered image uses harbor.internal/opengent.
    let hasHelm = false;
    try {
      execFileSync("helm", ["version", "--short"], { stdio: "ignore" });
      hasHelm = true;
    } catch {
      hasHelm = false;
    }
    if (hasHelm) {
      const rendered = execFileSync(
        "helm",
        [
          "template",
          "opengent",
          join(root, "deploy/helm/opengent"),
          "-f",
          outFile,
          "--set",
          "registry.enabled=true",
          "--set",
          "redis.bundled.enabled=true",
          "--set",
          "objectstore.silo.enabled=true",
          "--set",
          "sub2api.enabled=true",
        ],
        { cwd: root, encoding: "utf8" },
      );
      const images = [...rendered.matchAll(/^\s*image:\s*["']?([^"'\s]+)["']?/gm)].map((m) => m[1]);
      assert.ok(images.length > 0, "expected rendered Helm images");
      for (const img of images) {
        assert.ok(
          img.startsWith("harbor.internal/opengent/"),
          `unmapped external image found in offline Helm render: ${img}`,
        );
      }
      assert.ok(
        !rendered.includes("registry.cn-hangzhou.aliyuncs.com/opengent/runtime@sha256:"),
        "default public bootstrapImageRef leaked into offline Helm render",
      );
    }
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("publish-changed warns on same-commit base and formal-tag alias reuse", () => {
  const res = execFileSync(
    "bash",
    [
      "-c",
      "scripts/publish-changed.sh --base HEAD --head HEAD --dry-run 2>&1",
    ],
    { cwd: root, encoding: "utf8" },
  );
  assert.match(res, /WARNING: --base 'HEAD' resolves to the same commit as --head 'HEAD'/);

  const aliasRes = execFileSync(
    "bash",
    [
      "-c",
      "scripts/publish-changed.sh --base HEAD --head HEAD --version v0.1.16 --alias-from v0.1.15 --push --dry-run 2>&1",
    ],
    { cwd: root, encoding: "utf8" },
  );
  assert.match(aliasRes, /WARNING: --alias-from 'v0\.1\.15' on formal release tag 'v0\.1\.16'/);
});
