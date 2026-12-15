import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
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
    assert.match(yaml, /privateRegistries:\n\s+-\s+"harbor\.internal"/);
    assert.match(yaml, /k8sOperatorImage:\s+"harbor\.internal\/opengent\/operator:v0\.1\.15"/);
    assert.match(yaml, /k8sEgressImage:\s+"harbor\.internal\/opengent\/egress:v0\.1\.15"/);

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
      assert.match(rendered, /name:\s+OPENGENT_RUNTIME__PRIVATE_REGISTRIES\n\s+value:\s+"harbor\.internal"/);
      assert.match(rendered, /name:\s+OPENGENT_TUNNEL__K8S_OPERATOR_IMAGE\n\s+value:\s+"harbor\.internal\/opengent\/operator:v0\.1\.15"/);
      assert.match(rendered, /name:\s+OPENGENT_TUNNEL__K8S_EGRESS_IMAGE\n\s+value:\s+"harbor\.internal\/opengent\/egress:v0\.1\.15"/);

      // Verify P2 #22 (objectstore.existingSecret in registry.yaml) and P2 #23 (gateway.plugins.enabled / pluginsEnabled / plugins=null / seccomp).
      const extras = execFileSync(
        "helm",
        [
          "template",
          "opengent",
          join(root, "deploy/helm/opengent"),
          "--set",
          "registry.enabled=true",
          "--set",
          "registry.storage=s3",
          "--set",
          "objectstore.endpoint=s3.internal:9000",
          "--set",
          "objectstore.existingSecret=ext-s3-creds",
          "--set",
          "gateway.plugins.enabled=true",
        ],
        { cwd: root, encoding: "utf8" },
      );
      assert.match(extras, /name:\s+REGISTRY_STORAGE_S3_ACCESSKEY[\s\S]*?name:\s+ext-s3-creds/);
      assert.match(extras, /name:\s+REGISTRY_STORAGE_S3_SECRETKEY[\s\S]*?name:\s+ext-s3-creds/);
      assert.match(extras, /gateway-plugins:/);
      assert.match(extras, /name:\s+OPENGENT_MODEL_GATEWAY__PLUGIN_STORAGE_DIR\n\s+value:\s+\/var\/lib\/opengent-plugins/);
      assert.match(extras, /mountPath:\s+\/var\/lib\/opengent-plugins/);
      assert.match(extras, /fsGroup:\s+65532/);
      assert.match(extras, /seccompProfile:\n\s+type:\s+Unconfined/);

      const pluginsShorthand = execFileSync(
        "helm",
        ["template", "opengent", join(root, "deploy/helm/opengent"), "--set", "gateway.pluginsEnabled=true"],
        { cwd: root, encoding: "utf8" },
      );
      assert.match(pluginsShorthand, /gateway-plugins:/);
      assert.match(pluginsShorthand, /mountPath:\s+\/var\/lib\/opengent-plugins/);

      const pluginsNull = execFileSync(
        "helm",
        ["template", "opengent", join(root, "deploy/helm/opengent"), "--set", "gateway.plugins=null"],
        { cwd: root, encoding: "utf8" },
      );
      assert.ok(!pluginsNull.includes("gateway-plugins:"), "gateway.plugins=null must select standard gateway image");

      for (const badFlag of ["gateway.pluginsEnabled=false", "gateway.plugins.enabled=false"]) {
        assert.throws(
          () =>
            execFileSync(
              "helm",
              ["template", "opengent", join(root, "deploy/helm/opengent"), "--set-string", badFlag],
              { cwd: root, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] },
            ),
          /must be a boolean/,
          `expected --set-string ${badFlag} to fail boolean validation`,
        );
      }

      // Verify P2 #21 (opengent-operator Service has no updateStrategy; DaemonSet keeps it).
      const opRendered = execFileSync(
        "helm",
        [
          "template",
          "opengent-operator",
          join(root, "deploy/helm/opengent-operator"),
          "--namespace",
          "opengent-system",
        ],
        { cwd: root, encoding: "utf8" },
      );
      const docs = opRendered.split(/^---$/m);
      const egressSvc = docs.find((d) => /kind:\s+Service\b/.test(d) && /name:\s+opengent-egress\b/.test(d));
      const egressDs = docs.find((d) => /kind:\s+DaemonSet\b/.test(d) && /name:\s+opengent-egress\b/.test(d));
      assert.ok(egressSvc, "missing opengent-egress Service");
      assert.ok(egressDs, "missing opengent-egress DaemonSet");
      assert.ok(!/updateStrategy:/.test(egressSvc), "v1/Service must not declare spec.updateStrategy");
      assert.match(egressDs, /updateStrategy:/);

      // Verify P3 #10 (explicit pdb.minAvailable=0 must not be overwritten with default 1).
      const pdbZero = execFileSync(
        "helm",
        [
          "template",
          "opengent",
          join(root, "deploy/helm/opengent"),
          "--set",
          "server.replicas=2",
          "--set",
          "server.pdb.minAvailable=0",
          "--set",
          "gateway.replicas=2",
          "--set",
          "gateway.pdb.minAvailable=0",
          "--set",
          "redis.bundled.enabled=true",
        ],
        { cwd: root, encoding: "utf8" },
      );
      const pdbMatches = [...pdbZero.matchAll(/kind:\s+PodDisruptionBudget[\s\S]*?minAvailable:\s+(\d+)/g)].map((m) => m[1]);
      assert.deepEqual(pdbMatches, ["0", "0"], `expected server & gateway PDB minAvailable=0, got ${pdbMatches}`);

      const opPdbZero = execFileSync(
        "helm",
        [
          "template",
          "opengent-operator",
          join(root, "deploy/helm/opengent-operator"),
          "--namespace",
          "opengent-system",
          "--set",
          "replicaCount=2",
          "--set",
          "pdb.minAvailable=0",
        ],
        { cwd: root, encoding: "utf8" },
      );
      assert.match(opPdbZero, /kind:\s+PodDisruptionBudget[\s\S]*?minAvailable:\s+0\b/);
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

test("publish-changed rejects historical --head outside dry-run (shallow-clone safe), promotes egress for explicit --targets node, and propagates custom namespace T3_ARTIFACT_REPO", () => {
  // Run historical --head test inside a self-contained 2-commit repo so it succeeds even in depth=1 CI checkouts.
  const shallowWork = mkdtempSync(join(tmpdir(), "og-publish-hist-"));
  try {
    execFileSync("git", ["init", "-q", shallowWork]);
    execFileSync("git", ["-C", shallowWork, "config", "user.email", "test@opengent.local"]);
    execFileSync("git", ["-C", shallowWork, "config", "user.name", "OpenGent Test"]);
    execFileSync("cp", ["-R", join(root, "scripts"), join(shallowWork, "scripts")]);
    writeFileSync(join(shallowWork, "README.md"), "v1\n");
    execFileSync("git", ["-C", shallowWork, "add", "."]);
    execFileSync("git", ["-C", shallowWork, "commit", "-q", "-m", "c1"]);
    writeFileSync(join(shallowWork, "README.md"), "v2\n");
    execFileSync("git", ["-C", shallowWork, "add", "README.md"]);
    execFileSync("git", ["-C", shallowWork, "commit", "-q", "-m", "c2"]);

    let errOutput = "";
    try {
      execFileSync(
        "bash",
        ["scripts/publish-changed.sh", "--head", "HEAD~1", "--targets", "server"],
        { cwd: shallowWork, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] },
      );
      assert.fail("expected publish-changed to reject --head HEAD~1 outside --dry-run");
    } catch (err) {
      errOutput = `${err.stdout ?? ""}${err.stderr ?? ""}`;
      assert.equal(err.status, 2);
    }
    assert.match(errOutput, /refusing to build\/publish with --head 'HEAD~1'/);
  } finally {
    rmSync(shallowWork, { recursive: true, force: true });
  }

  // Explicit --targets node must still promote egress when matching egress:<version> is absent (P2 #27).
  const nodeRes = execFileSync(
    "bash",
    ["scripts/publish-changed.sh", "--targets", "node", "--push", "--dry-run"],
    { cwd: root, encoding: "utf8" },
  );
  assert.match(nodeRes, /promoting egress to build list/);
  assert.match(nodeRes, /built=\[node egress\]/);

  const nsRes = execFileSync(
    "bash",
    [
      "scripts/publish-changed.sh",
      "--namespace",
      "registry.example.test/custom",
      "--targets",
      "gateway,runtime",
      "--dry-run",
    ],
    { cwd: root, encoding: "utf8" },
  );
  assert.match(nsRes, /T3_ARTIFACT_REPO=registry\.example\.test\/custom\/t3code \.\/scripts\/fetch-t3-runtime\.sh/);
  assert.match(nsRes, /T3_ARTIFACT=registry\.example\.test\/custom\/t3code:/);
});

test("build-offline-bundle manifest label extractor parses labels without stdin collision (P2 #26)", () => {
  const work = mkdtempSync(join(tmpdir(), "og-manifest-extract-"));
  try {
    const scriptText = readFileSync(join(root, "scripts/build-offline-bundle.sh"), "utf8");
    const match = scriptText.match(/RUNTIME_LABELS_JSON="\$runtime_labels" python3 - "\$OUT\/runtime-manifest\.json" <<'PY'[\s\S]*?\nPY/);
    assert.ok(match, "expected RUNTIME_LABELS_JSON heredoc extractor in build-offline-bundle.sh");
    const labels = JSON.stringify({
      "io.opengent.runtime.schema": "1",
      "io.opengent.runtime.version": "v0.2.0",
      "io.opengent.runtime.t3_version": "0.1.15",
      "io.opengent.runtime.features": "trusted_issuer,managed_policy",
      "io.opengent.runtime.variant": "full",
      "io.opengent.runtime.cli_order": "codex,claude-code",
      "io.opengent.runtime.cli.codex": "0.118.0",
      "io.opengent.runtime.cli.claude-code": "2.1.300",
    });
    const outFile = join(work, "runtime-manifest.json");
    execFileSync("bash", ["-euo", "pipefail", "-c", match[0]], {
      cwd: root,
      env: { ...process.env, runtime_labels: labels, OUT: work },
      encoding: "utf8",
    });
    const doc = JSON.parse(readFileSync(outFile, "utf8"));
    assert.equal(doc.schema, 1);
    assert.equal(doc.version, "v0.2.0");
    assert.equal(doc.variant, "full");
    assert.deepEqual(doc.cli_order, ["codex", "claude-code"]);
    assert.deepEqual(doc.clis, { "claude-code": "2.1.300", codex: "0.118.0" });
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("verify_t3_archive_contents fails inside if-condition when CLI archive is corrupt even if web archive passes", () => {
  const work = mkdtempSync(join(tmpdir(), "og-t3-verify-"));
  try {
    // Create a valid web archive with index.html and a corrupt x64/arm64 CLI archive.
    writeFileSync(join(work, "index.html"), "<html>ok</html>");
    execFileSync("tar", ["-czf", join(work, "t3-web-opengent-0.1.15-og-deadbeef01.tar.gz"), "-C", work, "index.html"]);
    writeFileSync(join(work, "t3-0.1.15-og-deadbeef01-linux-x64.tar.gz"), "not-a-tar");
    writeFileSync(join(work, "t3-0.1.15-og-deadbeef01-linux-arm64.tar.gz"), "not-a-tar");

    const script = `
      set -euo pipefail
      . "${join(root, "scripts/t3-version.sh")}"
      if verify_t3_archive_contents "${work}" "0.1.15-og-deadbeef01" "deadbeef01" 2>/dev/null; then
        echo "UNEXPECTED_PASS"
        exit 0
      fi
      echo "EXPECTED_FAIL"
    `;
    const out = execFileSync("bash", ["-c", script], { cwd: root, encoding: "utf8" }).trim();
    assert.equal(out, "EXPECTED_FAIL");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("build-runtime-multiarch rejects reserved tags (CLI args and VERSION env) and safely splits quoted RUNTIME_BUILD_ARGS", () => {
  for (const args of [
    ["--image", "registry.example.test/opengent/runtime:latest", "--dry-run"],
    ["--image", "registry.example.test/opengent/runtime:main", "--dry-run"],
    ["--image", "registry.example.test/opengent/runtime:v0.2.0", "--runtime-version", "master", "--dry-run"],
  ]) {
    let status = 0;
    try {
      execFileSync("bash", ["scripts/build-runtime-multiarch.sh", ...args], {
        cwd: root,
        encoding: "utf8",
        stdio: ["ignore", "pipe", "pipe"],
      });
    } catch (err) {
      status = err.status ?? 1;
    }
    assert.equal(status, 2, `expected exit 2 for reserved tag args: ${args.join(" ")}`);
  }

  let envStatus = 0;
  try {
    execFileSync(
      "bash",
      ["scripts/build-runtime-multiarch.sh", "--image", "registry.example.test/opengent/runtime:v0.2.0", "--dry-run"],
      {
        cwd: root,
        env: { ...process.env, VERSION: "main" },
        encoding: "utf8",
        stdio: ["ignore", "pipe", "pipe"],
      },
    );
  } catch (err) {
    envStatus = err.status ?? 1;
  }
  assert.equal(envStatus, 2, "expected exit 2 when VERSION=main is supplied via env");

  const splitOut = execFileSync(
    "python3",
    [
      "-c",
      'import json, shlex, sys; print(json.dumps(shlex.split(sys.argv[1])))',
      '--label "desc=hello world" --no-cache',
    ],
    { encoding: "utf8" },
  );
  assert.deepEqual(JSON.parse(splitOut), ["--label", "desc=hello world", "--no-cache"]);

  // Makefile must NOT expand Make $(shell ...) or shell $(...) inside RUNTIME_BUILD_ARGS (P2 #33).
  const makeDryRun = execFileSync("make", ["-n", "runtime-image-multiarch", "VERSION=v0.2.0"], {
    cwd: root,
    env: {
      ...process.env,
      RUNTIME_BUILD_ARGS: '--label "name=$(shell printf probe_confirmed)"',
    },
    encoding: "utf8",
  });
  assert.ok(!makeDryRun.includes("name=probe_confirmed") && makeDryRun.includes("$(shell printf probe_confirmed)"), `Make expanded RUNTIME_BUILD_ARGS: ${makeDryRun}`);
});

test("publish-changed warns when explicit --targets omits diff-affected sibling binaries (shallow-clone safe)", () => {
  const work = mkdtempSync(join(tmpdir(), "og-publish-omit-warn-"));
  try {
    execFileSync("git", ["init", "-q", work]);
    execFileSync("git", ["-C", work, "config", "user.email", "test@opengent.local"]);
    execFileSync("git", ["-C", work, "config", "user.name", "OpenGent Test"]);
    execFileSync("cp", ["-R", join(root, "scripts"), join(work, "scripts")]);

    mkdirSync(join(work, "server/cmd/server"), { recursive: true });
    mkdirSync(join(work, "server/cmd/gateway"), { recursive: true });
    mkdirSync(join(work, "server/internal/shared"), { recursive: true });

    writeFileSync(
      join(work, "server/cmd/server/main.go"),
      'package main\nimport _ "github.com/opengent7/opengent/server/internal/shared"\nfunc main() {}\n',
    );
    writeFileSync(
      join(work, "server/cmd/gateway/main.go"),
      'package main\nimport _ "github.com/opengent7/opengent/server/internal/shared"\nfunc main() {}\n',
    );
    writeFileSync(join(work, "server/internal/shared/shared.go"), "package shared\nconst V = 1\n");

    execFileSync("git", ["-C", work, "add", "."]);
    execFileSync("git", ["-C", work, "commit", "-q", "-m", "base"]);

    writeFileSync(join(work, "server/internal/shared/shared.go"), "package shared\nconst V = 2\n");
    execFileSync("git", ["-C", work, "add", "server/internal/shared/shared.go"]);
    execFileSync("git", ["-C", work, "commit", "-q", "-m", "shared change affecting server and gateway"]);

    const res = spawnSync(
      "bash",
      ["scripts/publish-changed.sh", "--base", "HEAD~1", "--head", "HEAD", "--targets", "server", "--skip-t3", "--dry-run"],
      { cwd: work, encoding: "utf8" },
    );
    assert.equal(res.status, 0, `unexpected status ${res.status}: ${res.stderr}`);
    assert.match(res.stderr, /WARNING: explicit --targets 'server' omits diff-affected target\(s\):.*gateway/);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});
