import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { appendFileSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { availableParallelism, tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { describe, test } from "node:test";

import { GIT_HOOK_ENV_VARS, sanitizedGitEnv } from "./harness-audit.mjs";

for (const key of GIT_HOOK_ENV_VARS) {
  delete process.env[key];
}
const cleanBaseEnv = sanitizedGitEnv(process.env);

function execFileAsync(cmd, args, opts = {}) {
  return new Promise((resolve, reject) => {
    const child = execFile(cmd, args, { maxBuffer: 64 * 1024 * 1024, ...opts }, (err, stdout, stderr) => {
      if (err) {
        err.status = typeof err.code === "number" ? err.code : 1;
        err.stdout = stdout;
        err.stderr = stderr;
        reject(err);
        return;
      }
      resolve(stdout);
    });
    if (opts.input !== undefined) {
      child.stdin.end(opts.input);
    }
  });
}

async function awaitAllSettledOrThrow(promises) {
  const settled = await Promise.allSettled(promises);
  const errors = settled.filter((r) => r.status === "rejected").map((r) => r.reason);
  if (errors.length === 1) throw errors[0];
  if (errors.length > 1) throw new AggregateError(errors, `${errors.length} parallel tasks failed`);
  return settled.map((r) => r.value);
}

const MAX_CAPTURE_BYTES = 16 * 1024 * 1024;

function spawnAsync(cmd, args, opts = {}) {
  return new Promise((resolve, reject) => {
    const child = spawn(cmd, args, { ...opts, stdio: opts.input !== undefined ? ["pipe", "pipe", "pipe"] : ["ignore", "pipe", "pipe"] });
    const stdoutChunks = [];
    const stderrChunks = [];
    let totalBytes = 0;
    let overflowed = false;
    const onData = (chunks) => (chunk) => {
      if (overflowed) return;
      totalBytes += chunk.length;
      if (totalBytes > MAX_CAPTURE_BYTES) {
        overflowed = true;
        try {
          child.kill("SIGKILL");
        } catch {
          // ignore
        }
        return;
      }
      chunks.push(chunk);
    };
    child.stdout.on("data", onData(stdoutChunks));
    child.stderr.on("data", onData(stderrChunks));
    child.on("error", reject);
    child.on("close", (code, signal) => {
      if (overflowed) {
        reject(new Error(`${cmd} output exceeded ${MAX_CAPTURE_BYTES} bytes`));
        return;
      }
      resolve({
        status: code,
        signal,
        stdout: Buffer.concat(stdoutChunks).toString("utf8"),
        stderr: Buffer.concat(stderrChunks).toString("utf8"),
      });
    });
    if (opts.input !== undefined) {
      child.stdin.end(opts.input);
    }
  });
}

const root = join(dirname(new URL(import.meta.url).pathname), "..");

describe("scripts-suite: offline-and-publish", { concurrency: Math.max(2, Math.min(6, availableParallelism())) }, () => {
test("build-offline-bundle includes all default non-profiled compose images (including mailpit)", async () => {
  const defaultImgs = (await execFileAsync("bash", ["scripts/build-offline-bundle.sh", "--list-third-party"], {
    cwd: root,
    encoding: "utf8",
  }))
    .trim()
    .split("\n")
    .filter(Boolean);

  assert.ok(defaultImgs.some((i) => i.startsWith("postgres:")), `missing postgres in ${defaultImgs}`);
  assert.ok(defaultImgs.some((i) => i.includes("mailpit")), `missing mailpit in ${defaultImgs}`);
  assert.ok(defaultImgs.some((i) => i.startsWith("registry:")), `missing registry in ${defaultImgs}`);
  assert.ok(!defaultImgs.some((i) => i.includes("sub2api")), `unexpected optional sub2api in default list`);
  assert.ok(!defaultImgs.some((i) => i.includes("silo")), `unexpected optional silo in default list`);

  const allImgs = (await execFileAsync(
    "bash",
    ["scripts/build-offline-bundle.sh", "--include-optional", "--list-third-party"],
    { cwd: root, encoding: "utf8" },
  ))
    .trim()
    .split("\n")
    .filter(Boolean);

  assert.ok(allImgs.some((i) => i.includes("sub2api")), "missing sub2api with --include-optional");
  assert.ok(allImgs.some((i) => i.includes("silo")), "missing silo with --include-optional");
  assert.ok(allImgs.some((i) => i.includes("valkey")), "missing valkey with --include-optional");
});

test("offline install.sh render-values remaps all Helm third-party and runtime images", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-offline-values-"));
  try {
    const manifest = {
      version: "v0.1.15",
      third_party_images: [
        "postgres:18-alpine",
        "axllent/mailpit:v1.27",
        "registry:3@sha256:01cd312e67026f06f5d89c3e133a4a9adc7cb9eeb9b1194e0b2954dfd770efd2",
        "pgsty/silo:RELEASE.2026-10-15T00-00-00Z@sha256:aaac6bce13eb99316b3c88bd20143fc3c38ab607585256a411a095c44ee57f62",
        "weishaw/sub2api:0.2.33@sha256:0392930b475559b335a61447f6bdfccbf802c30daa506393a7e9ec8ae3db9569",
        "valkey/valkey:8.1-alpine@sha256:081c2f5cb575efc901aa80ff9cdbd1ec6a301682fd35e1ebb4b0990a4a4a8507",
      ],
    };
    writeFileSync(join(work, "manifest.json"), JSON.stringify(manifest));
    const scriptCopy = join(work, "install.sh");
    writeFileSync(scriptCopy, readFileSync(join(root, "deploy/offline/install.sh"), "utf8"), { mode: 0o755 });
    const outFile = join(work, "values-offline.yaml");

    await execFileAsync(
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
    assert.match(yaml, /sub2api:\n\s+image:\s+harbor\.internal\/opengent\/third-party\/sub2api:0\.2\.33/);
    assert.match(yaml, /redisImage:\s+harbor\.internal\/opengent\/third-party\/valkey:8\.1-alpine/);
    assert.match(yaml, /bootstrapImageRef:\s+"harbor\.internal\/opengent\/runtime@sha256:a{64}"/);
    assert.match(yaml, /privateRegistries:\n\s+-\s+"harbor\.internal"/);
    assert.match(yaml, /k8sOperatorImage:\s+"harbor\.internal\/opengent\/operator:v0\.1\.15"/);
    assert.match(yaml, /k8sEgressImage:\s+"harbor\.internal\/opengent\/egress:v0\.1\.15"/);

    // If helm is installed, also render the real chart and verify every rendered image uses harbor.internal/opengent.
    let hasHelm = false;
    try {
      await execFileAsync("helm", ["version", "--short"], { stdio: "ignore" });
      hasHelm = true;
    } catch {
      hasHelm = false;
    }
    if (hasHelm) {
      const rendered = await execFileAsync(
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
      const extras = await execFileAsync(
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

      const pluginsShorthand = await execFileAsync(
        "helm",
        ["template", "opengent", join(root, "deploy/helm/opengent"), "--set", "gateway.pluginsEnabled=true"],
        { cwd: root, encoding: "utf8" },
      );
      assert.match(pluginsShorthand, /gateway-plugins:/);
      assert.match(pluginsShorthand, /mountPath:\s+\/var\/lib\/opengent-plugins/);

      const pluginsNull = await execFileAsync(
        "helm",
        ["template", "opengent", join(root, "deploy/helm/opengent"), "--set", "gateway.plugins=null"],
        { cwd: root, encoding: "utf8" },
      );
      assert.ok(!pluginsNull.includes("gateway-plugins:"), "gateway.plugins=null must select standard gateway image");

      for (const badFlag of ["gateway.pluginsEnabled=false", "gateway.plugins.enabled=false"]) {
        await assert.rejects(
          async () =>
            await execFileAsync(
              "helm",
              ["template", "opengent", join(root, "deploy/helm/opengent"), "--set-string", badFlag],
              { cwd: root, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] },
            ),
          /must be a boolean/,
          `expected --set-string ${badFlag} to fail boolean validation`,
        );
      }

      // Verify P2 #21 (opengent-operator Service has no updateStrategy; DaemonSet keeps it).
      const opRendered = await execFileAsync(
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
      const pdbZero = await execFileAsync(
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

      const opPdbZero = await execFileAsync(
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

test("Helm charts remain nil-safe under --reuse-values upgrades from older releases", async (t) => {
  try {
    await execFileAsync("helm", ["version", "--short"], { stdio: "ignore" });
  } catch {
    t.skip("helm binary not available");
    return;
  }

  const splitDocs = (rendered) =>
    rendered
      .split(/^---$/m)
      .map((doc) => doc.trim())
      .filter(Boolean);
  const findDoc = (docs, kind, name) =>
    docs.find((doc) => new RegExp(`^kind:\\s+${kind}$`, "m").test(doc) && new RegExp(`^  name:\\s+${name}$`, "m").test(doc));

  // 1. opengent-operator: simulate --reuse-values from v0.1.7 / v0.1.15 where newly added sections are absent (nil).
  const opReuse = await execFileAsync(
    "helm",
    [
      "template",
      "opengent-operator",
      join(root, "deploy/helm/opengent-operator"),
      "--namespace",
      "opengent-system",
      "--set",
      "image.digest=null",
      "--set",
      "egress.digest=null",
      "--set",
      "egress.priorityClassName=null",
      "--set",
      "scheduleTimeout=null",
      "--set",
      "security=null",
      "--set",
      "admissionPolicies=null",
      "--set",
      "pdb=null",
      "--set",
      "metricsService=null",
      "--set",
      "builds=null",
      "--set",
      "registration=null",
    ],
    { cwd: root, encoding: "utf8" },
  );
  assert.ok(!opReuse.includes("<nil>"), "opengent-operator --reuse-values render must not emit <nil>");
  const opReuseDocs = splitDocs(opReuse);
  const opPdbDoc = findDoc(opReuseDocs, "PodDisruptionBudget", "opengent-operator");
  assert.ok(opPdbDoc, "pdb=null must still render default operator PodDisruptionBudget");
  assert.match(opPdbDoc, /^\s+minAvailable:\s+1$/m);
  const opMetricsSvcDoc = findDoc(opReuseDocs, "Service", "opengent-operator-metrics");
  assert.ok(opMetricsSvcDoc, "metricsService=null must still render default opengent-operator-metrics Service");
  assert.match(opMetricsSvcDoc, /^\s+port:\s+8080$/m);
  const opDeployDoc = findDoc(opReuseDocs, "Deployment", "opengent-operator");
  assert.ok(opDeployDoc, "missing opengent-operator Deployment");
  assert.match(opDeployDoc, /name:\s+OPENGENT_OPERATOR_BUILDS_ENABLED\n\s+value:\s+"0"/);
  assert.ok(!opDeployDoc.includes("OPENGENT_OPERATOR_L1_USER_NAMESPACES"), "security=null must not enable L1 user namespaces");
  assert.ok(!opReuseDocs.some((d) => /^kind:\s+ValidatingAdmissionPolicy$/m.test(d)), "admissionPolicies=null must not render policies");

  // Explicit opt-out and egress=null must suppress their respective resources without crashing.
  const opDisabled = await execFileAsync(
    "helm",
    [
      "template",
      "opengent-operator",
      join(root, "deploy/helm/opengent-operator"),
      "--namespace",
      "opengent-system",
      "--set",
      "pdb.enabled=false",
      "--set",
      "metricsService.enabled=false",
      "--set",
      "egress=null",
    ],
    { cwd: root, encoding: "utf8" },
  );
  const opDisabledDocs = splitDocs(opDisabled);
  assert.ok(!findDoc(opDisabledDocs, "PodDisruptionBudget", "opengent-operator"), "pdb.enabled=false must suppress operator PDB");
  assert.ok(!findDoc(opDisabledDocs, "Service", "opengent-operator-metrics"), "metricsService.enabled=false must suppress metrics Service");
  assert.ok(!findDoc(opDisabledDocs, "DaemonSet", "opengent-egress"), "egress=null must suppress opengent-egress DaemonSet");
  assert.ok(!findDoc(opDisabledDocs, "Service", "opengent-egress"), "egress=null must suppress opengent-egress Service");

  // Admission policies must include opengent-builds when builds.enabled=true and exclude it when builds=null.
  const opPoliciesWithBuilds = await execFileAsync(
    "helm",
    [
      "template",
      "opengent-operator",
      join(root, "deploy/helm/opengent-operator"),
      "--namespace",
      "opengent-system",
      "--set",
      "admissionPolicies.enabled=true",
      "--set",
      "builds.enabled=true",
    ],
    { cwd: root, encoding: "utf8" },
  );
  const scopePolicyWithBuilds = findDoc(splitDocs(opPoliciesWithBuilds), "ValidatingAdmissionPolicy", "opengent-operator-scope");
  assert.ok(scopePolicyWithBuilds, "missing opengent-operator-scope ValidatingAdmissionPolicy");
  assert.match(scopePolicyWithBuilds, /'opengent-builds'/);

  const opPoliciesNoBuilds = await execFileAsync(
    "helm",
    [
      "template",
      "opengent-operator",
      join(root, "deploy/helm/opengent-operator"),
      "--namespace",
      "opengent-system",
      "--set",
      "admissionPolicies.enabled=true",
      "--set",
      "builds=null",
    ],
    { cwd: root, encoding: "utf8" },
  );
  const scopePolicyNoBuilds = findDoc(splitDocs(opPoliciesNoBuilds), "ValidatingAdmissionPolicy", "opengent-operator-scope");
  assert.ok(scopePolicyNoBuilds, "missing opengent-operator-scope ValidatingAdmissionPolicy with builds=null");
  assert.ok(!scopePolicyNoBuilds.includes("'opengent-builds'"), "builds=null must not allow opengent-builds namespace");

  for (const [flag, value, pattern] of [
    ["--set", "pdb=false", /pdb must be a map or null/],
    ["--set-string", "pdb.enabled=false", /pdb\.enabled must be a boolean/],
    ["--set", "metricsService=false", /metricsService must be a map or null/],
    ["--set-string", "metricsService.enabled=false", /metricsService\.enabled must be a boolean/],
    ["--set", "admissionPolicies=false", /admissionPolicies must be a map or null/],
    ["--set-string", "admissionPolicies.enabled=false", /admissionPolicies\.enabled must be a boolean/],
    ["--set", "security=false", /security must be a map or null/],
    ["--set-string", "security.l1UserNamespaces=false", /security\.l1UserNamespaces must be a boolean/],
    ["--set", "egress=false", /egress must be a map or null/],
    ["--set-string", "egress.enabled=false", /egress\.enabled must be a boolean/],
    ["--set", "builds=false", /builds must be a map or null/],
    ["--set-string", "builds.enabled=false", /builds\.enabled must be a boolean/],
    ["--set-string", "builds.javaDB=false", /builds\.javaDB must be a boolean/],
  ]) {
    await assert.rejects(
      async () =>
        await execFileAsync(
          "helm",
          [
            "template",
            "opengent-operator",
            join(root, "deploy/helm/opengent-operator"),
            "--namespace",
            "opengent-system",
            flag,
            value,
          ],
          { cwd: root, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] },
        ),
      pattern,
      `expected ${flag} ${value} to fail validation`,
    );
  }

  // 2. opengent platform chart: simulate --reuse-values from v0.1.7 / v0.1.15.
  const platformReuse = await execFileAsync(
    "helm",
    [
      "template",
      "opengent",
      join(root, "deploy/helm/opengent"),
      "--set",
      "server.replicas=2",
      "--set",
      "gateway.replicas=2",
      "--set",
      "redis.bundled.enabled=true",
      "--set",
      "objectstore.silo.enabled=true",
      "--set",
      "secrets.legacyAADWrite=null",
      "--set",
      "auth=null",
      "--set",
      "database.requiredMigrationVersion=null",
      "--set",
      "server.terminationGracePeriodSeconds=null",
      "--set",
      "server.preStopSleepSeconds=null",
      "--set",
      "server.affinity=null",
      "--set",
      "server.topologySpreadConstraints=null",
      "--set",
      "server.pdb=null",
      "--set",
      "gateway.terminationGracePeriodSeconds=null",
      "--set",
      "gateway.preStopSleepSeconds=null",
      "--set",
      "gateway.affinity=null",
      "--set",
      "gateway.topologySpreadConstraints=null",
      "--set",
      "gateway.pdb=null",
      "--set",
      "gateway.trustedProxies=null",
      "--set",
      "gateway.pluginsEnabled=null",
      "--set",
      "gateway.plugins=null",
      "--set",
      "tunnel.k8sOperatorImage=null",
      "--set",
      "tunnel.k8sEgressImage=null",
      "--set",
      "modelGateway.pluginDigestMismatch=null",
      "--set",
      "modelGateway.pluginSandboxMode=null",
      "--set",
      "modelGateway.blockPrivateUpstreams=null",
      "--set",
      "modelGateway.allowedPrivateUpstreams=null",
      "--set",
      "targets=null",
      "--set",
      "imageBuild.allowTenantBuilders=null",
      "--set",
      "imageBuild.requireSandboxedBuilders=null",
      "--set",
      "runtime=null",
      "--set",
      "objectstore.existingSecret=null",
      "--set",
      "objectstore.silo.resources=null",
    ],
    { cwd: root, encoding: "utf8" },
  );
  assert.ok(!platformReuse.includes("<nil>"), "opengent --reuse-values render must not emit <nil>");
  const platformReuseDocs = splitDocs(platformReuse);
  const srvPdbDoc = findDoc(platformReuseDocs, "PodDisruptionBudget", "opengent-server");
  const gwPdbDoc = findDoc(platformReuseDocs, "PodDisruptionBudget", "opengent-gateway");
  assert.ok(srvPdbDoc && /^\s+minAvailable:\s+1$/m.test(srvPdbDoc), "server.pdb=null must render server PDB with minAvailable=1");
  assert.ok(gwPdbDoc && /^\s+minAvailable:\s+1$/m.test(gwPdbDoc), "gateway.pdb=null must render gateway PDB with minAvailable=1");
  const srvDeployDoc = findDoc(platformReuseDocs, "Deployment", "opengent-server");
  assert.ok(srvDeployDoc, "missing opengent-server Deployment");
  assert.match(srvDeployDoc, /name:\s+OPENGENT_AUTH__SSO_FLOW_V2\n\s+value:\s+"false"/);
  assert.match(srvDeployDoc, /name:\s+OPENGENT_TARGETS__BLOCK_PRIVATE_TARGETS\n\s+value:\s+"true"/);
  const gwDeployDoc = findDoc(platformReuseDocs, "Deployment", "opengent-gateway");
  assert.ok(gwDeployDoc, "missing opengent-gateway Deployment");
  assert.match(gwDeployDoc, /name:\s+OPENGENT_MODEL_GATEWAY__BLOCK_PRIVATE_UPSTREAMS\n\s+value:\s+"true"/);
  const siloStsDoc = findDoc(platformReuseDocs, "StatefulSet", "opengent-silo");
  assert.ok(siloStsDoc, "missing opengent-silo StatefulSet");
  assert.match(siloStsDoc, /^\s{10}resources:\n\s{12}\{\}$/m, "objectstore.silo.resources=null must render {} on Silo container");

  // Explicit opt-out of private-range blocking must preserve boolean false on both Server and Gateway.
  const platformPrivateOptOut = await execFileAsync(
    "helm",
    [
      "template",
      "opengent",
      join(root, "deploy/helm/opengent"),
      "--set",
      "targets.blockPrivateTargets=false",
      "--set",
      "modelGateway.blockPrivateUpstreams=false",
    ],
    { cwd: root, encoding: "utf8" },
  );
  const optOutDocs = splitDocs(platformPrivateOptOut);
  const optOutSrv = findDoc(optOutDocs, "Deployment", "opengent-server");
  const optOutGw = findDoc(optOutDocs, "Deployment", "opengent-gateway");
  assert.ok(optOutSrv, "missing opengent-server Deployment for private opt-out");
  assert.ok(optOutGw, "missing opengent-gateway Deployment for private opt-out");
  assert.match(optOutSrv, /name:\s+OPENGENT_TARGETS__BLOCK_PRIVATE_TARGETS\n\s+value:\s+"false"/);
  assert.match(optOutGw, /name:\s+OPENGENT_MODEL_GATEWAY__BLOCK_PRIVATE_UPSTREAMS\n\s+value:\s+"false"/);

  // Nullifying whole modelGateway and gateway.relay maps must render typed defaults and never "<nil>".
  const platformNullSections = await execFileAsync(
    "helm",
    [
      "template",
      "opengent",
      join(root, "deploy/helm/opengent"),
      "--set",
      "modelGateway=null",
      "--set",
      "gateway.relay=null",
    ],
    { cwd: root, encoding: "utf8" },
  );
  assert.ok(!platformNullSections.includes("<nil>"), "modelGateway=null / gateway.relay=null must never emit <nil>");
  const nullSectionDocs = splitDocs(platformNullSections);
  for (const deployName of ["opengent-server", "opengent-gateway"]) {
    const dep = findDoc(nullSectionDocs, "Deployment", deployName);
    assert.ok(dep, `missing ${deployName} Deployment when modelGateway=null`);
    assert.match(dep, /name:\s+OPENGENT_MODEL_GATEWAY__ENABLED\n\s+value:\s+"false"/);
    assert.match(dep, /name:\s+OPENGENT_MODEL_GATEWAY__ATTEMPT_UNKNOWN_AFTER\n\s+value:\s+"1h"/);
  }

  const platformPdbDisabled = await execFileAsync(
    "helm",
    [
      "template",
      "opengent",
      join(root, "deploy/helm/opengent"),
      "--set",
      "server.replicas=2",
      "--set",
      "gateway.replicas=2",
      "--set",
      "redis.bundled.enabled=true",
      "--set",
      "server.pdb.enabled=false",
      "--set",
      "gateway.pdb.enabled=false",
    ],
    { cwd: root, encoding: "utf8" },
  );
  const platformPdbDisabledDocs = splitDocs(platformPdbDisabled);
  assert.ok(!findDoc(platformPdbDisabledDocs, "PodDisruptionBudget", "opengent-server"), "server.pdb.enabled=false must suppress server PDB");
  assert.ok(!findDoc(platformPdbDisabledDocs, "PodDisruptionBudget", "opengent-gateway"), "gateway.pdb.enabled=false must suppress gateway PDB");

  for (const [flag, value, pattern] of [
    ["--set", "server.pdb=false", /server\.pdb must be a map or null/],
    ["--set-string", "server.pdb.enabled=false", /server\.pdb\.enabled must be a boolean/],
    ["--set", "gateway.pdb=false", /gateway\.pdb must be a map or null/],
    ["--set-string", "gateway.pdb.enabled=false", /gateway\.pdb\.enabled must be a boolean/],
    ["--set", "auth=false", /auth must be a map or null/],
    ["--set-string", "auth.ssoFlowV2=false", /auth\.ssoFlowV2 must be a boolean/],
    ["--set", "modelGateway=false", /modelGateway must be a map or null/],
    ["--set-string", "modelGateway.enabled=false", /modelGateway\.enabled must be a boolean/],
    ["--set-string", "modelGateway.blockPrivateUpstreams=false", /modelGateway\.blockPrivateUpstreams must be a boolean/],
    ["--set", "targets=false", /targets must be a map or null/],
    ["--set-string", "targets.blockPrivateTargets=false", /targets\.blockPrivateTargets must be a boolean/],
  ]) {
    await assert.rejects(
      async () =>
        await execFileAsync("helm", ["template", "opengent", join(root, "deploy/helm/opengent"), flag, value], {
          cwd: root,
          encoding: "utf8",
          stdio: ["ignore", "pipe", "pipe"],
        }),
      pattern,
      `expected ${flag} ${value} to fail validation`,
    );
  }
});

test("publish-changed warns on same-commit base and formal-tag alias reuse", async () => {
  const res = await execFileAsync(
    "bash",
    [
      "-c",
      "scripts/publish-changed.sh --base HEAD --head HEAD --dry-run 2>&1",
    ],
    { cwd: root, env: cleanBaseEnv, encoding: "utf8" },
  );
  assert.match(res, /WARNING: --base 'HEAD' resolves to the same commit as --head 'HEAD'/);

  const aliasRes = await execFileAsync(
    "bash",
    [
      "-c",
      "scripts/publish-changed.sh --base HEAD --head HEAD --version v0.1.16 --alias-from v0.1.15 --push --dry-run 2>&1",
    ],
    { cwd: root, env: cleanBaseEnv, encoding: "utf8" },
  );
  assert.match(aliasRes, /WARNING: --alias-from 'v0\.1\.15' on formal release tag 'v0\.1\.16'/);
});

test("publish-changed rejects historical --head outside dry-run (shallow-clone safe), promotes egress for explicit --targets node, and propagates custom namespace T3_ARTIFACT_REPO", async () => {
  // Run historical --head test inside a self-contained 2-commit repo so it succeeds even in depth=1 CI checkouts,
  // and stub docker for the offline registry.example.test --dry-run check so it never blocks on live DNS timeouts.
  const shallowWork = mkdtempSync(join(tmpdir(), "og-publish-hist-"));
  const fakeDockerBin = mkdtempSync(join(tmpdir(), "og-publish-fake-docker-"));
  try {
    writeFileSync(
      join(fakeDockerBin, "docker"),
      "#!/usr/bin/env bash\nexit 1\n",
      { mode: 0o755 },
    );
    const offlineEnv = { ...cleanBaseEnv, PATH: `${fakeDockerBin}:${cleanBaseEnv.PATH || ""}` };

    const historicalCheck = (async () => {
      await execFileAsync("git", ["init", "-q", shallowWork], { env: cleanBaseEnv });
      await execFileAsync("git", ["-C", shallowWork, "config", "user.email", "test@opengent.local"], { env: cleanBaseEnv });
      await execFileAsync("git", ["-C", shallowWork, "config", "user.name", "OpenGent Test"], { env: cleanBaseEnv });
      await execFileAsync("cp", ["-R", join(root, "scripts"), join(shallowWork, "scripts")], { env: cleanBaseEnv });
      writeFileSync(join(shallowWork, "README.md"), "v1\n");
      await execFileAsync("git", ["-C", shallowWork, "add", "."], { env: cleanBaseEnv });
      await execFileAsync("git", ["-C", shallowWork, "commit", "-q", "-m", "c1"], { env: cleanBaseEnv });
      writeFileSync(join(shallowWork, "README.md"), "v2\n");
      await execFileAsync("git", ["-C", shallowWork, "add", "README.md"], { env: cleanBaseEnv });
      await execFileAsync("git", ["-C", shallowWork, "commit", "-q", "-m", "c2"], { env: cleanBaseEnv });

      let errOutput = "";
      try {
        await execFileAsync(
          "bash",
          ["scripts/publish-changed.sh", "--head", "HEAD~1", "--targets", "server"],
          { cwd: shallowWork, env: offlineEnv, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] },
        );
        assert.fail("expected publish-changed to reject --head HEAD~1 outside --dry-run");
      } catch (err) {
        errOutput = `${err.stdout ?? ""}${err.stderr ?? ""}`;
        assert.equal(err.status, 2);
      }
      assert.match(errOutput, /refusing to build\/publish with --head 'HEAD~1'/);
    })();

    const [, nodeRes, nsRes] = await awaitAllSettledOrThrow([
      historicalCheck,
      // Explicit --targets node must still promote egress when matching egress:<version> is absent (P2 #27).
      execFileAsync(
        "bash",
        ["scripts/publish-changed.sh", "--targets", "node", "--push", "--dry-run"],
        { cwd: root, env: offlineEnv, encoding: "utf8" },
      ),
      execFileAsync(
        "bash",
        [
          "scripts/publish-changed.sh",
          "--namespace",
          "registry.example.test/custom",
          "--targets",
          "gateway,runtime",
          "--dry-run",
        ],
        { cwd: root, env: offlineEnv, encoding: "utf8" },
      ),
    ]);

    assert.match(nodeRes, /promoting egress to build list/);
    assert.match(nodeRes, /built=\[node egress\]/);
    assert.match(nsRes, /T3_ARTIFACT_REPO=registry\.example\.test\/custom\/t3code \.\/scripts\/fetch-t3-runtime\.sh/);
    assert.match(nsRes, /T3_ARTIFACT=registry\.example\.test\/custom\/t3code:/);
  } finally {
    rmSync(shallowWork, { recursive: true, force: true });
    rmSync(fakeDockerBin, { recursive: true, force: true });
  }
});

test("build-offline-bundle manifest label extractor parses labels without stdin collision (P2 #26)", async () => {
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
    await execFileAsync("bash", ["-euo", "pipefail", "-c", match[0]], {
      cwd: root,
      env: { ...cleanBaseEnv, runtime_labels: labels, OUT: work },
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

test("verify_t3_archive_contents fails inside if-condition when CLI archive is corrupt even if web archive passes", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-t3-verify-"));
  try {
    // Create a valid web archive with index.html and a corrupt x64/arm64 CLI archive.
    writeFileSync(join(work, "index.html"), "<html>ok</html>");
    await execFileAsync("tar", ["-czf", join(work, "t3-web-opengent-0.1.15-og-deadbeef01.tar.gz"), "-C", work, "index.html"]);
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
    const out = (await execFileAsync("bash", ["-c", script], { cwd: root, encoding: "utf8" })).trim();
    assert.equal(out, "EXPECTED_FAIL");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("build-runtime-multiarch rejects reserved tags (CLI args and VERSION env) and Makefile leaves RUNTIME_BUILD_ARGS unexpanded", async () => {
  for (const args of [
    ["--image", "registry.example.test/opengent/runtime:latest", "--dry-run"],
    ["--image", "registry.example.test/opengent/runtime:main", "--dry-run"],
    ["--image", "registry.example.test/opengent/runtime:v0.2.0", "--runtime-version", "master", "--dry-run"],
  ]) {
    let status = 0;
    try {
      await execFileAsync("bash", ["scripts/build-runtime-multiarch.sh", ...args], {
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
    await execFileAsync(
      "bash",
      ["scripts/build-runtime-multiarch.sh", "--image", "registry.example.test/opengent/runtime:v0.2.0", "--dry-run"],
      {
        cwd: root,
        env: { ...cleanBaseEnv, VERSION: "main" },
        encoding: "utf8",
        stdio: ["ignore", "pipe", "pipe"],
      },
    );
  } catch (err) {
    envStatus = err.status ?? 1;
  }
  assert.equal(envStatus, 2, "expected exit 2 when VERSION=main is supplied via env");

  // Makefile must NOT expand Make $(shell ...) or shell $(...) inside RUNTIME_BUILD_ARGS (P2 #33).
  const makeDryRun = await execFileAsync("make", ["-n", "runtime-image-multiarch", "VERSION=v0.2.0"], {
    cwd: root,
    env: {
      ...cleanBaseEnv,
      RUNTIME_BUILD_ARGS: '--label "name=$(shell printf probe_confirmed)"',
    },
    encoding: "utf8",
  });
  assert.ok(!makeDryRun.includes("name=probe_confirmed") && makeDryRun.includes("$(shell printf probe_confirmed)"), `Make expanded RUNTIME_BUILD_ARGS: ${makeDryRun}`);
});

test("publish-changed warns when explicit --targets omits diff-affected sibling binaries (shallow-clone safe)", async () => {
  if (cleanBaseEnv.OG_ISOLATION_CHILD_SENTINEL) {
    appendFileSync(cleanBaseEnv.OG_ISOLATION_CHILD_SENTINEL, "offline-publish-omit\n");
  }
  const work = mkdtempSync(join(tmpdir(), "og-publish-omit-warn-"));
  try {
    await execFileAsync("git", ["init", "-q", work], { env: cleanBaseEnv });
    await execFileAsync("git", ["-C", work, "config", "user.email", "test@opengent.local"], { env: cleanBaseEnv });
    await execFileAsync("git", ["-C", work, "config", "user.name", "OpenGent Test"], { env: cleanBaseEnv });
    await execFileAsync("cp", ["-R", join(root, "scripts"), join(work, "scripts")], { env: cleanBaseEnv });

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

    await execFileAsync("git", ["-C", work, "add", "."], { env: cleanBaseEnv });
    await execFileAsync("git", ["-C", work, "commit", "-q", "-m", "base"], { env: cleanBaseEnv });

    writeFileSync(join(work, "server/internal/shared/shared.go"), "package shared\nconst V = 2\n");
    await execFileAsync("git", ["-C", work, "add", "server/internal/shared/shared.go"], { env: cleanBaseEnv });
    await execFileAsync("git", ["-C", work, "commit", "-q", "-m", "shared change affecting server and gateway"], { env: cleanBaseEnv });

    const res = await spawnAsync(
      "bash",
      ["scripts/publish-changed.sh", "--base", "HEAD~1", "--head", "HEAD", "--targets", "server", "--skip-t3", "--dry-run"],
      { cwd: work, env: cleanBaseEnv, encoding: "utf8" },
    );
    assert.equal(res.status, 0, `unexpected status ${res.status}: ${res.stderr}`);
    assert.match(res.stderr, /WARNING: explicit --targets 'server' omits diff-affected target\(s\):.*gateway/);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("t3code-preflight --require-sync-ledger validates D-140 ledger alignment across sync, follow-up, stale, pre-merge, and offline cases", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-t3-ledger-"));
  const gitEnv = {
    ...cleanBaseEnv,
    GIT_AUTHOR_NAME: "Test",
    GIT_AUTHOR_EMAIL: "test@example.com",
    GIT_COMMITTER_NAME: "Test",
    GIT_COMMITTER_EMAIL: "test@example.com",
  };
  const git = async (cwd, ...args) =>
    (await execFileAsync("git", ["-C", cwd, ...args], { env: gitEnv, encoding: "utf8" })).trim();
  const runPreflight = async (repoDir, extraArgs = []) => {
    try {
      const stdout = await execFileAsync("bash", ["scripts/t3code-preflight.sh", "--require-sync-ledger", ...extraArgs], {
        cwd: repoDir,
        env: gitEnv,
        encoding: "utf8",
        stdio: ["ignore", "pipe", "pipe"],
      });
      return { status: 0, output: stdout };
    } catch (err) {
      return {
        status: err.status ?? 1,
        output: `${err.stdout ?? ""}${err.stderr ?? ""}`,
      };
    }
  };
  const writeLedger = (repoDir, { summaryUp, rowUp, rowGl }) => {
    const doc = [
      "# T3 Code 私有镜像与上游同步",
      "",
      `当前上游基线为上游 \`main\` 的 \`${summaryUp}\`。`,
      "",
      "## 同步基线台账（D-140）",
      "",
      "| 日期 | 上游基线（`pingdotgg/t3code`） | 私有镜像 PR / gitlink | 跨仓边界 / 备注 |",
      "| --- | --- | --- | --- |",
      `| 2026-12-15 | \`${rowUp}\` | t3code#121 / \`${rowGl}\` | test |`,
      "",
    ].join("\n");
    mkdirSync(join(repoDir, "docs/runtime"), { recursive: true });
    writeFileSync(join(repoDir, "docs/runtime/dev-t3code-sync.md"), doc, "utf8");
  };

  try {
    // 1. Set up a bare origin remote for t3code with upstream/main and main histories.
    const originBare = join(work, "t3code-origin.git");
    await execFileAsync("git", ["init", "--bare", originBare], { env: gitEnv, stdio: "ignore" });

    const seed = join(work, "t3code-seed");
    mkdirSync(seed);
    await git(seed, "init", "-b", "main");
    writeFileSync(join(seed, "a.txt"), "base\n");
    await git(seed, "add", ".");
    await git(seed, "commit", "-m", "initial upstream");
    const up1 = await git(seed, "rev-parse", "HEAD");
    await git(seed, "branch", "upstream/main", up1);

    // OpenGent patch on main
    writeFileSync(join(seed, "opengent.txt"), "og1\n");
    await git(seed, "add", ".");
    await git(seed, "commit", "-m", "feat(opengent): initial patch");

    // Advance upstream/main to up2, then merge via a PR branch + merge commit (simulating GitHub --merge)
    await git(seed, "checkout", "upstream/main");
    writeFileSync(join(seed, "a.txt"), "up2\n");
    await git(seed, "add", ".");
    await git(seed, "commit", "-m", "upstream commit 2");
    const up2 = await git(seed, "rev-parse", "HEAD");

    await git(seed, "checkout", "-b", "chore/merge-upstream-20261214", "main");
    await git(seed, "merge", "--no-ff", up2, "-m", "chore(t3code): merge upstream main");
    const pr1Tip = await git(seed, "rev-parse", "HEAD");
    await git(seed, "checkout", "main");
    await git(seed, "merge", "--no-ff", pr1Tip, "-m", "Merge pull request #120 from opengent7/chore/merge-upstream-20261214");
    const sync1Merge = await git(seed, "rev-parse", "HEAD");

    // Non-sync OpenGent follow-up PR merge commit on top of sync1Merge (matches real PR --merge shape)
    await git(seed, "checkout", "-b", "fix/opengent-followup", "main");
    writeFileSync(join(seed, "opengent.txt"), "og2\n");
    await git(seed, "add", ".");
    await git(seed, "commit", "-m", "fix(opengent): non-sync follow-up");
    const followupPrTip = await git(seed, "rev-parse", "HEAD");
    await git(seed, "checkout", "main");
    await git(seed, "merge", "--no-ff", followupPrTip, "-m", "Merge pull request #122 from opengent7/fix/opengent-followup");
    const followup1 = await git(seed, "rev-parse", "HEAD");

    // Second upstream advance + merge
    await git(seed, "checkout", "upstream/main");
    writeFileSync(join(seed, "a.txt"), "up3\n");
    await git(seed, "add", ".");
    await git(seed, "commit", "-m", "upstream commit 3");
    const up3 = await git(seed, "rev-parse", "HEAD");

    await git(seed, "checkout", "-b", "chore/merge-upstream-20261215", "main");
    await git(seed, "merge", "--no-ff", up3, "-m", "chore(t3code): merge upstream main");
    const pr2Tip = await git(seed, "rev-parse", "HEAD");
    await git(seed, "checkout", "main");
    await git(seed, "merge", "--no-ff", pr2Tip, "-m", "Merge pull request #121 from opengent7/chore/merge-upstream-20261215");
    const sync2Merge = await git(seed, "rev-parse", "HEAD");

    await git(seed, "remote", "add", "origin", originBare);
    await git(seed, "push", "origin", "main", "upstream/main");

    // 2. Set up main repo fixture with scripts/t3code-preflight.sh and initialized t3code clone.
    const mainRepo = join(work, "opengent");
    mkdirSync(join(mainRepo, "scripts"), { recursive: true });
    writeFileSync(
      join(mainRepo, "scripts/t3code-preflight.sh"),
      readFileSync(join(root, "scripts/t3code-preflight.sh"), "utf8"),
      { mode: 0o755 },
    );
    await git(mainRepo, "init", "-b", "main");
    await execFileAsync("git", ["clone", originBare, join(mainRepo, "t3code")], { env: gitEnv, stdio: "ignore" });
    await git(join(mainRepo, "t3code"), "fetch", "origin", "+refs/heads/upstream/main:refs/remotes/origin/upstream/main");

    // Case A: Exact sync1Merge matches ledger (up2 / sync1Merge) -> PASS
    await git(join(mainRepo, "t3code"), "checkout", "--detach", sync1Merge);
    writeLedger(mainRepo, { summaryUp: up2.slice(0, 10), rowUp: up2.slice(0, 10), rowGl: sync1Merge.slice(0, 10) });
    let res = await runPreflight(mainRepo);
    assert.equal(res.status, 0, `expected PASS on exact sync merge, got: ${res.output}`);

    // Case B: Non-sync OpenGent follow-up commit on top of sync1Merge -> PASS (zero false positive)
    await git(join(mainRepo, "t3code"), "checkout", "--detach", followup1);
    res = await runPreflight(mainRepo);
    assert.equal(res.status, 0, `expected PASS on non-sync follow-up commit, got: ${res.output}`);

    // Case C: Newer upstream sync (sync2Merge) while ledger still lists sync1Merge -> FAIL
    await git(join(mainRepo, "t3code"), "checkout", "--detach", sync2Merge);
    res = await runPreflight(mainRepo);
    assert.notEqual(res.status, 0, "expected FAIL when ledger is stale after newer upstream merge");
    assert.match(res.output, /top ledger upstream baseline/);

    // Case D: Ledger updates upstream SHA to up3 but records pre-merge pr2Tip instead of sync2Merge -> FAIL
    writeLedger(mainRepo, { summaryUp: up3.slice(0, 10), rowUp: up3.slice(0, 10), rowGl: pr2Tip.slice(0, 10) });
    res = await runPreflight(mainRepo);
    assert.notEqual(res.status, 0, "expected FAIL when ledger gitlink records pre-merge PR tip");
    assert.match(res.output, /top ledger gitlink/);

    // Case E: Ledger table updated to up3/sync2Merge, but summary paragraph still shows up2 -> FAIL
    writeLedger(mainRepo, { summaryUp: up2.slice(0, 10), rowUp: up3.slice(0, 10), rowGl: sync2Merge.slice(0, 10) });
    res = await runPreflight(mainRepo);
    assert.notEqual(res.status, 0, "expected FAIL when summary paragraph disagrees with top ledger row");
    assert.match(res.output, /当前上游基线/);

    // Case F: Both table and summary updated to up3/sync2Merge -> PASS
    writeLedger(mainRepo, { summaryUp: up3.slice(0, 10), rowUp: up3.slice(0, 10), rowGl: sync2Merge.slice(0, 10) });
    res = await runPreflight(mainRepo);
    assert.equal(res.status, 0, `expected PASS when table and summary match sync2Merge, got: ${res.output}`);

    // Case F2: Deep follow-up chain (>10 commits after sync2Merge) validates both O(1) exact match and
    // exponential/binary-search error reporting when ledger erroneously records a follow-up commit.
    await git(seed, "checkout", "main");
    let deepFollowup = sync2Merge;
    for (let i = 1; i <= 12; i++) {
      writeFileSync(join(seed, "opengent.txt"), `og-deep-${i}\n`);
      await git(seed, "add", ".");
      await git(seed, "commit", "-m", `fix(opengent): follow-up ${i}`);
      deepFollowup = await git(seed, "rev-parse", "HEAD");
    }
    await git(seed, "push", "origin", "main");
    await git(join(mainRepo, "t3code"), "fetch", "origin", "main");
    await git(join(mainRepo, "t3code"), "checkout", "--detach", deepFollowup);
    res = await runPreflight(mainRepo);
    assert.equal(res.status, 0, `expected PASS across 12 follow-up commits after sync2Merge, got: ${res.output}`);
    writeLedger(mainRepo, { summaryUp: up3.slice(0, 10), rowUp: up3.slice(0, 10), rowGl: deepFollowup.slice(0, 10) });
    res = await runPreflight(mainRepo);
    assert.notEqual(res.status, 0, "expected FAIL when ledger records a follow-up commit instead of sync2Merge");
    assert.match(res.output, new RegExp(`merge commit \\(${sync2Merge.slice(0, 10)}\\)`));
    await git(join(mainRepo, "t3code"), "checkout", "--detach", sync2Merge);
    writeLedger(mainRepo, { summaryUp: up3.slice(0, 10), rowUp: up3.slice(0, 10), rowGl: sync2Merge.slice(0, 10) });

    // Case G: Offline fallback (no origin/upstream/main ref):
    //   G1: matching ledger on sync2Merge -> PASS
    //   G2: unrecorded merge-upstream commit after ledger gitlink -> FAIL
    //   G3: upstream baseline not an ancestor of ledger gitlink -> FAIL
    await git(join(mainRepo, "t3code"), "update-ref", "-d", "refs/remotes/origin/upstream/main");
    res = await runPreflight(mainRepo);
    assert.equal(res.status, 0, `expected PASS in offline mode when ledger matches sync2Merge, got: ${res.output}`);
    assert.match(res.output, /verified sync ledger \(offline\)/);

    writeLedger(mainRepo, { summaryUp: up2.slice(0, 10), rowUp: up2.slice(0, 10), rowGl: sync1Merge.slice(0, 10) });
    res = await runPreflight(mainRepo);
    assert.notEqual(res.status, 0, "expected FAIL in offline mode on unrecorded merge-upstream commit");
    assert.match(res.output, /unrecorded upstream sync merge/);

    writeLedger(mainRepo, { summaryUp: up3.slice(0, 10), rowUp: up3.slice(0, 10), rowGl: sync1Merge.slice(0, 10) });
    res = await runPreflight(mainRepo);
    assert.notEqual(res.status, 0, "expected FAIL when ledger upstream baseline is not an ancestor of ledger gitlink");
    assert.match(res.output, /not an ancestor of ledger gitlink/);

    // Case H: Online --require-pushed --require-sync-ledger automatically fetches origin/upstream/main
    writeLedger(mainRepo, { summaryUp: up3.slice(0, 10), rowUp: up3.slice(0, 10), rowGl: sync2Merge.slice(0, 10) });
    res = await runPreflight(mainRepo, ["--require-pushed"]);
    assert.equal(res.status, 0, `expected PASS with --require-pushed fetching origin/upstream/main, got: ${res.output}`);
    assert.match(res.output, /verified sync ledger baseline=/);

    // Case I: --require-pushed fails closed if origin/upstream/main cannot be fetched
    await git(originBare, "branch", "-D", "upstream/main");
    res = await runPreflight(mainRepo, ["--require-pushed"]);
    assert.notEqual(res.status, 0, "expected fail-closed when --require-pushed cannot fetch origin/upstream/main");
    assert.match(res.output, /failed to fetch origin\/upstream\/main/);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("t3code-preflight parallel heavy jobs overlap concurrently, preserve output/failure order, reject shallow parent cutoffs, and clean up descendants on INT/TERM/HUP", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-t3-preflight-par-"));
  const gitEnv = {
    ...cleanBaseEnv,
    GIT_AUTHOR_NAME: "Test",
    GIT_AUTHOR_EMAIL: "test@example.com",
    GIT_COMMITTER_NAME: "Test",
    GIT_COMMITTER_EMAIL: "test@example.com",
  };
  const git = async (cwd, ...args) =>
    (await execFileAsync("git", ["-C", cwd, ...args], { env: gitEnv, encoding: "utf8" })).trim();

  try {
    const originBare = join(work, "origin.git");
    await execFileAsync("git", ["init", "--bare", originBare], { env: gitEnv });
    const seed = join(work, "seed");
    mkdirSync(seed);
    await git(seed, "init", "-b", "main");
    writeFileSync(join(seed, "a.txt"), "base\n");
    await git(seed, "add", ".");
    await git(seed, "commit", "-m", "root");
    const c1 = await git(seed, "rev-parse", "HEAD");
    writeFileSync(join(seed, "a.txt"), "v2\n");
    await git(seed, "add", ".");
    await git(seed, "commit", "-m", "second");
    const c2 = await git(seed, "rev-parse", "HEAD");
    await git(seed, "branch", "upstream/main", c2);
    await git(seed, "remote", "add", "origin", originBare);
    await git(seed, "push", "origin", "main", "upstream/main");

    // 1. Shallow clone where ledger_gl_full's parent (c1) is grafted away must fail closed, never misclassify as root.
    const shallowRepo = join(work, "shallow-main");
    mkdirSync(join(shallowRepo, "scripts"), { recursive: true });
    mkdirSync(join(shallowRepo, "docs/runtime"), { recursive: true });
    writeFileSync(join(shallowRepo, "scripts/t3code-preflight.sh"), readFileSync(join(root, "scripts/t3code-preflight.sh"), "utf8"), { mode: 0o755 });
    await git(shallowRepo, "init", "-b", "main");
    await execFileAsync("git", ["clone", "--depth", "1", "--branch", "main", `file://${originBare}`, join(shallowRepo, "t3code")], { env: gitEnv });
    await git(join(shallowRepo, "t3code"), "fetch", "--depth", "1", "origin", "+refs/heads/upstream/main:refs/remotes/origin/upstream/main");
    writeFileSync(
      join(shallowRepo, "docs/runtime/dev-t3code-sync.md"),
      `# T3\n\n当前上游基线为上游 \`main\` 的 \`${c2.slice(0, 10)}\`。\n\n## 同步基线台账（D-140）\n\n| 日期 | 上游 | gitlink | 备注 |\n| --- | --- | --- | --- |\n| 2026-12-26 | \`${c2.slice(0, 10)}\` | \`${c2.slice(0, 10)}\` | shallow |\n`,
    );
    const shallowRes = await spawnAsync("bash", ["scripts/t3code-preflight.sh", "--require-sync-ledger"], {
      cwd: shallowRepo,
      env: gitEnv,
    });
    assert.notEqual(shallowRes.status, 0, "shallow clone missing first parent must fail closed");
    assert.match(shallowRes.stderr, /shallow t3code repository cannot authoritatively verify/);
    assert.ok(c1.length === 40);

    // 2. Parallel heavy jobs (sdk_sync + artifact): controlled stubs prove overlap, deterministic stdout/stderr order,
    // first-only / last-only / dual failures, and descendant process-group termination on INT, TERM, HUP.
    const parRepo = join(work, "par-main");
    const fakeBin = join(work, "bin");
    mkdirSync(join(parRepo, "scripts"), { recursive: true });
    mkdirSync(fakeBin, { recursive: true });
    writeFileSync(join(parRepo, "scripts/t3code-preflight.sh"), readFileSync(join(root, "scripts/t3code-preflight.sh"), "utf8"), { mode: 0o755 });
    await git(parRepo, "init", "-b", "main");
    await execFileAsync("git", ["clone", "--branch", "main", originBare, join(parRepo, "t3code")], { env: gitEnv });
    mkdirSync(join(parRepo, "t3code/packages/opengent-sdk"), { recursive: true });

    const sdkPidFile = join(work, "sdk-descendant.pid");
    const artPidFile = join(work, "art-descendant.pid");
    const barrierDir = join(work, "barrier");
    mkdirSync(barrierDir, { recursive: true });
    writeFileSync(
      join(parRepo, "scripts/sync-t3code-sdk.sh"),
      `#!/usr/bin/env bash
set -euo pipefail
if [ "\${OG_HANG_SDK:-0}" = "1" ]; then
  sleep 30 &
  printf '%s\n' "$!" > "${sdkPidFile}.tmp"
  mv "${sdkPidFile}.tmp" "${sdkPidFile}"
  wait
fi
if [ "\${OG_BARRIER:-0}" = "1" ]; then
  touch "${barrierDir}/sdk.ready"
  for _ in $(seq 1 60); do [ -f "${barrierDir}/art.ready" ] && break; sleep 0.05; done
  [ -f "${barrierDir}/art.ready" ] || { echo "barrier timeout: artifact did not overlap" >&2; exit 99; }
fi
sleep "\${OG_SDK_DELAY:-0}"
echo "sdk-sync-out"
echo "sdk-sync-err" >&2
exit "\${OG_SDK_RC:-0}"
`,
      { mode: 0o755 },
    );
    writeFileSync(
      join(fakeBin, "docker"),
      `#!/usr/bin/env bash
set -euo pipefail
if [ "\${OG_HANG_ART:-0}" = "1" ]; then
  sleep 30 &
  printf '%s\n' "$!" > "${artPidFile}.tmp"
  mv "${artPidFile}.tmp" "${artPidFile}"
  wait
fi
if [ "\${OG_BARRIER:-0}" = "1" ]; then
  touch "${barrierDir}/art.ready"
  for _ in $(seq 1 60); do [ -f "${barrierDir}/sdk.ready" ] && break; sleep 0.05; done
  [ -f "${barrierDir}/sdk.ready" ] || { echo "barrier timeout: sdk_sync did not overlap" >&2; exit 99; }
fi
sleep "\${OG_ART_DELAY:-0}"
echo "art-out"
echo "art-err" >&2
exit "\${OG_ART_RC:-0}"
`,
      { mode: 0o755 },
    );

    const parEnv = { ...gitEnv, PATH: `${fakeBin}:${gitEnv.PATH || ""}` };
    const okRun = await spawnAsync("bash", ["scripts/t3code-preflight.sh", "--require-sdk-sync", "--require-artifact"], {
      cwd: parRepo,
      env: { ...parEnv, OG_BARRIER: "1" },
    });
    assert.equal(okRun.status, 0, okRun.stderr);
    const sdkOutIdx = okRun.stdout.indexOf("sdk-sync-out");
    const artOutIdx = okRun.stdout.indexOf("verified artifact image");
    assert.ok(sdkOutIdx >= 0 && artOutIdx >= 0 && sdkOutIdx < artOutIdx, `unexpected stdout order: ${okRun.stdout}`);

    // First job fails (rc=3), second passes -> exit 3, both outputs in deterministic order.
    const firstFail = await spawnAsync("bash", ["scripts/t3code-preflight.sh", "--require-sdk-sync", "--require-artifact"], {
      cwd: parRepo,
      env: { ...parEnv, OG_SDK_RC: "3", OG_ART_RC: "0" },
    });
    assert.equal(firstFail.status, 3);
    assert.match(firstFail.stderr, /sdk-sync-err/);

    // First job passes, second fails -> exit 1, error message preserved.
    const secondFail = await spawnAsync("bash", ["scripts/t3code-preflight.sh", "--require-sdk-sync", "--require-artifact"], {
      cwd: parRepo,
      env: { ...parEnv, OG_SDK_RC: "0", OG_ART_RC: "1" },
    });
    assert.equal(secondFail.status, 1);
    assert.match(secondFail.stderr, /artifact image .* not found/);

    // Both jobs fail -> first job exit code wins deterministically, both stderr streams emitted in order.
    const bothFail = await spawnAsync("bash", ["scripts/t3code-preflight.sh", "--require-sdk-sync", "--require-artifact"], {
      cwd: parRepo,
      env: { ...parEnv, OG_SDK_RC: "4", OG_SDK_DELAY: "0.15", OG_ART_RC: "1", OG_ART_DELAY: "0" },
    });
    assert.equal(bothFail.status, 4);
    const sdkErrIdx = bothFail.stderr.indexOf("sdk-sync-err");
    const artErrIdx = bothFail.stderr.indexOf("artifact image");
    assert.ok(sdkErrIdx >= 0 && artErrIdx >= 0 && sdkErrIdx < artErrIdx, `unexpected stderr order: ${bothFail.stderr}`);

    // Signal cleanup for INT, TERM, HUP: descendant sleep processes must all terminate (no PPID=1 orphans).
    const readValidPid = (filePath) => {
      if (!existsSync(filePath)) return null;
      const raw = readFileSync(filePath, "utf8").trim();
      if (!/^[1-9][0-9]*$/.test(raw)) return null;
      const pid = Number(raw);
      return Number.isSafeInteger(pid) && pid > 1 ? pid : null;
    };
    const expectedCodes = { SIGINT: 130, SIGTERM: 143, SIGHUP: 129 };
    for (const sig of ["SIGINT", "SIGTERM", "SIGHUP"]) {
      rmSync(sdkPidFile, { force: true });
      rmSync(artPidFile, { force: true });
      const child = spawn("bash", ["scripts/t3code-preflight.sh", "--require-sdk-sync", "--require-artifact"], {
        cwd: parRepo,
        env: { ...parEnv, OG_HANG_SDK: "1", OG_HANG_ART: "1" },
        stdio: "ignore",
      });
      let sdkDescPid = null;
      let artDescPid = null;
      try {
        const deadline = Date.now() + 5000;
        while (Date.now() < deadline) {
          sdkDescPid = readValidPid(sdkPidFile);
          artDescPid = readValidPid(artPidFile);
          if (sdkDescPid !== null && artDescPid !== null) break;
          await new Promise((r) => setTimeout(r, 30));
        }
        assert.ok(sdkDescPid !== null && artDescPid !== null, `${sig}: valid descendant pids (>1) were not spawned`);
        const killStarted = Date.now();
        child.kill(sig);
        const closed = await new Promise((resolve) => {
          const timer = setTimeout(() => resolve({ timedOut: true, code: null, signal: null }), 5000);
          child.once("close", (code, signal) => {
            clearTimeout(timer);
            resolve({ timedOut: false, code, signal });
          });
        });
        assert.equal(closed.timedOut, false, `${sig}: parent did not terminate within 5s`);
        assert.ok(Date.now() - killStarted < 5000, `${sig}: termination took too long`);
        assert.ok(
          closed.signal === sig || closed.code === expectedCodes[sig],
          `${sig}: unexpected exit status code=${closed.code} signal=${closed.signal}`,
        );
        await new Promise((r) => setTimeout(r, 80));
        for (const [label, pid] of [["sdk", sdkDescPid], ["artifact", artDescPid]]) {
          let alive = true;
          try {
            process.kill(pid, 0);
          } catch {
            alive = false;
          }
          assert.equal(alive, false, `${sig}: ${label} descendant pid ${pid} survived parent signal`);
        }
      } finally {
        if (child.exitCode === null && child.signalCode === null) {
          try { child.kill("SIGKILL"); } catch {}
        }
        for (const pid of [sdkDescPid ?? readValidPid(sdkPidFile), artDescPid ?? readValidPid(artPidFile)]) {
          if (pid !== null) {
            try { process.kill(pid, "SIGKILL"); } catch {}
          }
        }
      }
    }
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("offline bundle copies sub2api-init-db.sh and Helm sub2api escapes redis password", async () => {
  const buildScript = readFileSync(join(root, "scripts/build-offline-bundle.sh"), "utf8");
  assert.match(buildScript, /deploy\/helm\/opengent\/files\/sub2api-init-db\.sh.*\$OUT\/compose\//);

  const installScript = readFileSync(join(root, "deploy/offline/install.sh"), "utf8");
  const sedMatch = installScript.match(/sed '([^']+sub2api-init-db[^']+)'/);
  assert.ok(sedMatch, "expected sub2api-init-db sed rewrite in deploy/offline/install.sh");
  const rewrittenCompose = await execFileAsync(
    "sed",
    [sedMatch[1], join(root, "deploy/compose/docker-compose.yml")],
    { cwd: root, encoding: "utf8" },
  );
  assert.ok(
    !rewrittenCompose.includes("../helm/opengent/files/sub2api-init-db.sh"),
    "install.sh sed rewrite must replace relative Helm sub2api-init-db.sh mount path",
  );
  assert.ok(
    rewrittenCompose.includes("./sub2api-init-db.sh"),
    "install.sh sed rewrite must mount ./sub2api-init-db.sh",
  );

  let hasHelm = false;
  try {
    await execFileAsync("helm", ["version", "--short"], { stdio: "ignore" });
    hasHelm = true;
  } catch {
    hasHelm = false;
  }
  if (hasHelm) {
    const rendered = await execFileAsync(
      "helm",
      [
        "template",
        "opengent",
        join(root, "deploy/helm/opengent"),
        "--set",
        "sub2api.enabled=true",
        "--set",
        "redis.bundled.enabled=true",
      ],
      { cwd: root, encoding: "utf8" },
    );
    const valkeyScripts = [];
    const lines = rendered.split("\n");
    for (let i = 0; i < lines.length; i++) {
      if (lines[i].trim() !== "args:" || lines[i + 1]?.trim() !== "- |") continue;
      const body = [];
      let j = i + 2;
      while (j < lines.length && !/^\s*env:\s*$/.test(lines[j])) {
        body.push(lines[j].trim());
        j++;
      }
      if (lines[j + 1]?.trim() === "- name: REDIS_PASSWORD") {
        valkeyScripts.push(body.join("\n").replace(/exec valkey-server -/, "cat"));
      }
    }
    assert.equal(valkeyScripts.length, 2, "expected both sub2api and bundled redis valkey scripts");
    for (const script of valkeyScripts) {
      const okOut = await execFileAsync("sh", ["-c", script], {
        env: { ...cleanBaseEnv, REDIS_PASSWORD: 'p"a\\s$1' },
        encoding: "utf8",
      });
      assert.match(okOut, /requirepass "p\\"a\\\\s\$1"/);
      for (const badPw of ["bad\npass", "bad\rpass", "trailing\n"]) {
        await assert.rejects(
          async () =>
            await execFileAsync("sh", ["-c", script], {
              env: { ...cleanBaseEnv, REDIS_PASSWORD: badPw },
              encoding: "utf8",
              stdio: ["ignore", "pipe", "pipe"],
            }),
          /must not contain newlines/,
        );
      }
    }
  }
});

test("Makefile runtime-image recipe avoids Bash 3.2 $(case ... in pat) hazard and parses under /bin/bash", async () => {
  const makefileRaw = readFileSync(join(root, "Makefile"), "utf8");
  assert.equal(
    /\$\$\(\s*case\b[^\n]*?\bin\s+[^(\n]/.test(makefileRaw),
    false,
    "Makefile must not embed unparenthesized 'case ... in pat)' inside $$(...) command substitution (breaks macOS /bin/bash 3.2)",
  );
  const dryMake = await execFileAsync("make", ["-n", "runtime-image", "RUNTIME_ARCH=amd64", "VERSION=v0.1.16-test"], {
    cwd: root,
    encoding: "utf8",
  });
  const syntaxRes = await spawnAsync("/bin/bash", ["-n"], {
    cwd: root,
    input: dryMake,
    encoding: "utf8",
  });
  assert.equal(syntaxRes.status, 0, `/bin/bash -n rejected runtime-image recipe:\n${syntaxRes.stderr}`);
});

function createStreamSshFixture({ localAmd64Present = "0" } = {}) {
  const work = mkdtempSync(join(tmpdir(), "og-stream-ssh-"));
  const binDir = join(work, "bin");
  const stateDir = join(work, "state");
  const remoteMockBin = join(work, "remote-mock-bin");
  mkdirSync(binDir, { recursive: true });
  mkdirSync(stateDir, { recursive: true });
  mkdirSync(remoteMockBin, { recursive: true });

  const layerA = `sha256:${"a".repeat(64)}`;
  const layerB = `sha256:${"b".repeat(64)}`;
  const staleLayer = `sha256:${"9".repeat(64)}`;

  writeFileSync(join(stateDir, "inspect_supports_platform"), "1\n");
  writeFileSync(join(stateDir, "save_supports_platform"), "1\n");
  writeFileSync(join(stateDir, "daemon_api_version"), "1.51\n");
  writeFileSync(join(stateDir, "local_version_rc"), "0\n");
  writeFileSync(join(stateDir, "local_version_raw_override"), "0\n");
  writeFileSync(join(stateDir, "local_version_raw_msg"), "\n");
  writeFileSync(join(stateDir, "local_driver_info"), 'overlayfs|[["driver-type","io.containerd.snapshotter.v1"]]\n');
  writeFileSync(join(stateDir, "local_info_rc"), "0\n");
  writeFileSync(join(stateDir, "local_inspect_force_err"), "0\n");
  writeFileSync(join(stateDir, "local_inspect_err_msg"), "Error response from daemon: unexpected inspect error (permission/template)\n");
  writeFileSync(join(stateDir, "local_inspect_force_ok_raw"), "0\n");
  writeFileSync(join(stateDir, "local_inspect_ok_raw_msg"), "\n");
  writeFileSync(join(stateDir, "local_pull_rc"), "0\n");
  writeFileSync(join(stateDir, "local_pull_out_msg"), "\n");
  writeFileSync(join(stateDir, "local_pull_err_msg"), "\n");
  writeFileSync(join(stateDir, "local_save_rc"), "0\n");
  writeFileSync(join(stateDir, "local_save_err_msg"), "\n");
  writeFileSync(join(stateDir, "local_amd64_present"), `${localAmd64Present}\n`);
  writeFileSync(join(stateDir, "local_amd64_layers"), `${layerA},${layerB}\n`);
  writeFileSync(join(stateDir, "local_default_arch"), "arm64\n");
  writeFileSync(join(stateDir, "local_default_layers"), `${staleLayer}\n`);
  writeFileSync(join(stateDir, "local_mediatype"), "application/vnd.oci.image.index.v1+json\n");
  writeFileSync(join(stateDir, "remote_arch"), "x86_64\n");
  writeFileSync(join(stateDir, "remote_info_rc"), "0\n");
  writeFileSync(join(stateDir, "remote_info_err_msg"), "ssh: permission denied or docker daemon unreachable\n");
  writeFileSync(join(stateDir, "remote_load_rc"), "0\n");
  writeFileSync(join(stateDir, "remote_load_stdout"), "Loaded image: opengent/gateway:v0.1.16\n");
  writeFileSync(join(stateDir, "remote_load_stderr"), "\n");
  writeFileSync(join(stateDir, "remote_inspect_rc"), "0\n");
  writeFileSync(join(stateDir, "remote_inspect_err_msg"), "\n");
  writeFileSync(join(stateDir, "remote_inspect_raw_override"), "0\n");
  writeFileSync(join(stateDir, "remote_inspect_raw_msg"), "\n");
  writeFileSync(join(stateDir, "remote_loaded_arch"), "amd64\n");
  writeFileSync(join(stateDir, "remote_loaded_layers"), `${layerA},${layerB}\n`);
  writeFileSync(join(stateDir, "interrupt_stage"), "none\n");
  writeFileSync(join(stateDir, "interrupt_marker"), "\n");
  writeFileSync(join(stateDir, "exec_real_remote_load"), "0\n");
  writeFileSync(join(stateDir, "exec_real_remote_probe"), "0\n");
  writeFileSync(join(stateDir, "local_save_large"), "0\n");
  writeFileSync(join(stateDir, "remote_load_exit_early"), "0\n");
  writeFileSync(join(stateDir, "log.txt"), "");
  writeFileSync(join(stateDir, "ssh_argv.txt"), "");
  writeFileSync(join(stateDir, "save_env.txt"), "");

    writeFileSync(
      join(binDir, "docker"),
      `#!/usr/bin/env bash
set -euo pipefail
STATE="${stateDir}"
echo "docker $*" >> "$STATE/log.txt"
api_ver="$(tr -d '\\n' < "$STATE/daemon_api_version")"
api_minor="\${api_ver#1.}"
case "$1" in
  version)
    if [ "$(tr -d '\\n' < "$STATE/local_version_raw_override")" = "1" ]; then
      cat "$STATE/local_version_raw_msg"
    else
      printf '%s\\n' "$api_ver"
    fi
    lver_rc="$(tr -d '\\n' < "$STATE/local_version_rc")"
    exit "$lver_rc"
    ;;
  info)
    cat "$STATE/local_driver_info"
    linfo_rc="$(tr -d '\\n' < "$STATE/local_info_rc")"
    exit "$linfo_rc"
    ;;
  image)
    if [ "$2" = "inspect" ]; then
      if [ "\${3:-}" = "--help" ]; then
        if [ "$(tr -d '\\n' < "$STATE/inspect_supports_platform")" = "1" ]; then
          echo "--platform string"
        fi
        exit 0
      fi
      if [ "$(tr -d '\\n' < "$STATE/local_inspect_force_err")" = "1" ]; then
        cat "$STATE/local_inspect_err_msg" >&2
        exit 64
      fi
      if [ "$(tr -d '\\n' < "$STATE/local_inspect_force_ok_raw")" = "1" ]; then
        cat "$STATE/local_inspect_ok_raw_msg"
        exit 0
      fi
      req_plat=""
      req_fmt=""
      for ((i=3; i<=$#; i++)); do
        arg="\${!i}"
        if [ "$arg" = "--platform" ]; then
          next=$((i + 1))
          req_plat="\${!next}"
        elif [ "$arg" = "--format" ]; then
          next=$((i + 1))
          req_fmt="\${!next}"
        fi
      done
      if [ "$api_minor" -lt 48 ] && [[ "$req_fmt" == *".Descriptor"* ]]; then
        echo "Template parsing error: template: :1: can't evaluate field Descriptor in type inspect.ImageInspect" >&2
        exit 64
      fi
      mt="$(tr -d '\\n' < "$STATE/local_mediatype")"
      if [ -n "$req_plat" ]; then
        if [ "$(tr -d '\\n' < "$STATE/inspect_supports_platform")" != "1" ]; then
          echo "unknown flag: --platform" >&2
          exit 125
        fi
        if [ "$api_minor" -lt 49 ]; then
          echo "Error response from daemon: \\"--platform\\" requires API version 1.49, but the Docker daemon API version is $api_ver" >&2
          exit 1
        fi
        if [ "$req_plat" = "linux/amd64" ]; then
          if [ "$(tr -d '\\n' < "$STATE/local_amd64_present")" = "1" ]; then
            printf 'amd64|%s|%s\\n' "$(tr -d '\\n' < "$STATE/local_amd64_layers")" "$mt"
            exit 0
          fi
          echo "Error response from daemon: image was found but does not provide the specified platform (linux/amd64)" >&2
          exit 1
        fi
      fi
      if [ "$api_minor" -lt 48 ]; then
        printf '%s|%s|\\n' "$(tr -d '\\n' < "$STATE/local_default_arch")" "$(tr -d '\\n' < "$STATE/local_default_layers")"
      else
        printf '%s|%s|%s\\n' "$(tr -d '\\n' < "$STATE/local_default_arch")" "$(tr -d '\\n' < "$STATE/local_default_layers")" "$mt"
      fi
      exit 0
    fi
    ;;
  pull)
    pull_rc="$(tr -d '\\n' < "$STATE/local_pull_rc")"
    if [ "$pull_rc" != "0" ]; then
      cat "$STATE/local_pull_out_msg"
      cat "$STATE/local_pull_err_msg" >&2
      exit "$pull_rc"
    fi
    if [[ "$*" == *"--platform linux/amd64"* ]]; then
      echo "1" > "$STATE/local_amd64_present"
      exit 0
    fi
    exit 1
    ;;
  save)
    if [ "\${2:-}" = "--help" ]; then
      if [ "$(tr -d '\\n' < "$STATE/save_supports_platform")" = "1" ]; then
        echo "--platform string"
      fi
      exit 0
    fi
    if [[ "$*" == *"--platform"* ]]; then
      if [ "$(tr -d '\\n' < "$STATE/save_supports_platform")" != "1" ]; then
        echo "unknown flag: --platform" >&2
        exit 125
      fi
      if [ "$api_minor" -lt 48 ]; then
        echo "Error response from daemon: \\"--platform\\" requires API version 1.48, but the Docker daemon API version is $api_ver" >&2
        exit 1
      fi
    fi
    echo "COPYFILE_DISABLE=\${COPYFILE_DISABLE:-unset}" >> "$STATE/save_env.txt"
    save_rc="$(tr -d '\\n' < "$STATE/local_save_rc")"
    if [ "$save_rc" != "0" ]; then
      cat "$STATE/local_save_err_msg" >&2
      exit "$save_rc"
    fi
    if [ "$(tr -d '\\n' < "$STATE/local_save_large")" = "1" ]; then
      yes 'mock-image-tar-stream-padding-block-0123456789abcdef' | head -c 524288
      exit 0
    fi
    printf 'mock-image-tar-stream'
    exit 0
    ;;
esac
exit 1
`,
      { mode: 0o755 },
    );

    writeFileSync(
      join(binDir, "ssh"),
      `#!/usr/bin/env bash
set -euo pipefail
STATE="${stateDir}"
echo "ssh $*" >> "$STATE/log.txt"
printf 'ssh' >> "$STATE/ssh_argv.txt"
for a in "$@"; do
  printf ' [%s]' "$a" >> "$STATE/ssh_argv.txt"
done
printf '\\n' >> "$STATE/ssh_argv.txt"
int_stage="$(tr -d '\\n' < "$STATE/interrupt_stage")"
cmd="\${@: -1}"
if [[ "$cmd" == *"docker info"* ]]; then
  if [ "$int_stage" = "probe" ]; then
    cat "$STATE/interrupt_marker" >&2
    target_pid="$(tr -d '\\n ' < "$STATE/target_script_pid")"
    kill -TERM "$target_pid"
    exit 143
  fi
  if [ "$(tr -d '\\n' < "$STATE/exec_real_remote_probe")" = "1" ]; then
    PATH="${remoteMockBin}:/usr/bin:/bin" eval "$cmd"
    exit $?
  fi
  cat "$STATE/remote_arch"
  info_rc="$(tr -d '\\n' < "$STATE/remote_info_rc")"
  if [ "$info_rc" != "0" ]; then
    cat "$STATE/remote_info_err_msg" >&2
  fi
  exit "$info_rc"
fi
if [[ "$cmd" == *"docker load"* ]]; then
  if [ "$int_stage" = "load" ]; then
    cat >/dev/null
    cat "$STATE/interrupt_marker" >&2
    target_pid="$(tr -d '\\n ' < "$STATE/target_script_pid")"
    kill -TERM "$target_pid"
    exit 143
  fi
  if [ "$(tr -d '\\n' < "$STATE/exec_real_remote_load")" = "1" ]; then
    PATH="${remoteMockBin}:/usr/bin:/bin" eval "$cmd"
    exit $?
  fi
  load_rc="$(tr -d '\\n' < "$STATE/remote_load_rc")"
  if [ "$load_rc" = "0" ]; then
    if [[ "$cmd" == *"zstd -dc"* ]]; then
      zstd -dc >/dev/null
    else
      gzip -dc >/dev/null
    fi
  elif [ "$(tr -d '\\n' < "$STATE/remote_load_exit_early")" != "1" ]; then
    cat >/dev/null
  fi
  cat "$STATE/remote_load_stdout"
  cat "$STATE/remote_load_stderr" >&2
  exit "$load_rc"
fi
if [[ "$cmd" == *"docker image inspect"* ]]; then
  if [ "$int_stage" = "post" ]; then
    cat "$STATE/interrupt_marker" >&2
    target_pid="$(tr -d '\\n ' < "$STATE/target_script_pid")"
    kill -TERM "$target_pid"
    exit 143
  fi
  rc="$(tr -d '\\n' < "$STATE/remote_inspect_rc")"
  if [ "$rc" != "0" ]; then
    cat "$STATE/remote_inspect_err_msg" >&2
    exit "$rc"
  fi
  if [ "$(tr -d '\\n' < "$STATE/remote_inspect_raw_override")" = "1" ]; then
    cat "$STATE/remote_inspect_raw_msg"
    exit 0
  fi
  printf '%s|%s\\n' "$(tr -d '\\n' < "$STATE/remote_loaded_arch")" "$(tr -d '\\n' < "$STATE/remote_loaded_layers")"
  exit 0
fi
exit 1
`,
      { mode: 0o755 },
    );

  const env = { ...cleanBaseEnv, PATH: `${binDir}:${cleanBaseEnv.PATH || ""}` };
  return {
    work,
    binDir,
    stateDir,
    remoteMockBin,
    env,
    layerA,
    layerB,
    staleLayer,
    cleanup: () => rmSync(work, { recursive: true, force: true }),
  };
}

test("stream-images-ssh.sh: input validation, credential redaction, and remote arch probe failures", async () => {
  const { work, stateDir, env, layerA, cleanup } = createStreamSshFixture();
  try {
    const probeMarkerInput = "DUMMY_SENTINEL_MARKER_987654";
    const badImg = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", `user:${probeMarkerInput}@registry.example/repo:v1`],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(badImg.status, 2);
    assert.equal(badImg.stdout.includes(probeMarkerInput), false, "stdout leaked credential sentinel");
    assert.equal(badImg.stderr.includes(probeMarkerInput), false, "stderr leaked credential sentinel");

    const badHost = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", `ops:${probeMarkerInput}@stream-host.example.invalid`, "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(badHost.status, 2);
    assert.equal(badHost.stdout.includes(probeMarkerInput), false);
    assert.equal(badHost.stderr.includes(probeMarkerInput), false);

    const bracketIpv6Host = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "[::1]", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(bracketIpv6Host.status, 2, "bracketed IPv6 host syntax must be rejected");

    // Digest-only references (@sha256:...) must be rejected upfront because docker save | docker load drops digest refs on classic stores.
    const digestOnlyRef = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", `opengent/gateway@${layerA}`],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(digestOnlyRef.status, 2);
    assert.match(digestOnlyRef.stderr, /digest-only/);

    const conflictPlat = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--platform", "linux/arm64", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(conflictPlat.status, 1, "explicit --platform arm64 must fail against remote amd64 host");
    assert.match(conflictPlat.stderr, /conflicts with remote host/);
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save"), false);

    // Missing docker CLI on PATH must fail upfront (exit 2) even under --pull-missing --dry-run (without /usr/bin on PATH so /usr/bin/docker on Linux CI cannot leak in)!
    const noDockerBin = join(work, "no-docker-bin");
    mkdirSync(noDockerBin, { recursive: true });
    writeFileSync(join(noDockerBin, "ssh"), "#!/bin/bash\necho x86_64\nexit 0\n", { mode: 0o755 });
    const missingDockerRes = await spawnAsync(
      "/bin/bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...cleanBaseEnv, PATH: noDockerBin }, encoding: "utf8" },
    );
    assert.equal(missingDockerRes.status, 2, "missing docker CLI must exit 2 before planning pulls");
    assert.match(missingDockerRes.stderr, /'docker' CLI not found/);
    assert.equal(missingDockerRes.stdout.includes("planned pull"), false);

    // Partial stdout ("x86_64") with non-zero SSH exit (255) AND synthetic proxy credential in stderr must fail closed
    // using a fixed allowlisted category without leaking any raw stderr/stdout credentials!
    const proxySentinel = "DUMMY_SSH_PROXY_MARKER_111";
    writeFileSync(join(stateDir, "remote_info_rc"), "255\n");
    writeFileSync(join(stateDir, "remote_info_err_msg"), `ssh proxy Permission denied (Authorization: Bearer ${proxySentinel})\n`);
    const sshProbeFail = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(sshProbeFail.status, 1, "non-zero SSH exit on architecture probe must fail closed");
    assert.match(sshProbeFail.stderr, /failed to detect remote Docker architecture.*category=ssh_auth_or_permission_denied.*exit=255/);
    assert.equal(sshProbeFail.stdout.includes(proxySentinel), false, "stdout leaked SSH proxy credential");
    assert.equal(sshProbeFail.stderr.includes(proxySentinel), false, "stderr leaked SSH proxy credential");
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker pull"), false);
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save"), false);

    // Docker daemon socket permission denied and zsh 'command not found: docker' must classify as remote_docker_unavailable.
    writeFileSync(
      join(stateDir, "remote_info_err_msg"),
      `permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock (Bearer ${proxySentinel})\n`,
    );
    const socketDeniedProbe = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(socketDeniedProbe.status, 1);
    assert.match(socketDeniedProbe.stderr, /category=remote_docker_unavailable/);
    assert.equal(socketDeniedProbe.stderr.includes(proxySentinel), false);

    writeFileSync(join(stateDir, "remote_info_rc"), "127\n");
    writeFileSync(join(stateDir, "remote_info_err_msg"), "zsh:1: command not found: docker\n");
    const zshMissingDockerProbe = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(zshMissingDockerProbe.status, 1);
    assert.match(zshMissingDockerProbe.stderr, /category=remote_docker_unavailable.*exit=127/);
    writeFileSync(join(stateDir, "remote_info_rc"), "0\n");

    const stdoutSentinel = "Bearer_DUMMY_REMOTE_STDOUT_222";
    writeFileSync(join(stateDir, "remote_arch"), `${stdoutSentinel}\n`);
    const badRemoteStdout = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(badRemoteStdout.status, 1);
    assert.match(badRemoteStdout.stderr, /unsupported remote Docker architecture returned/);
    assert.equal(badRemoteStdout.stdout.includes(stdoutSentinel), false);
    assert.equal(badRemoteStdout.stderr.includes(stdoutSentinel), false);
    writeFileSync(join(stateDir, "remote_arch"), "x86_64\n");
  } finally {
    cleanup();
  }
});

test("stream-images-ssh.sh: unexpected local inspect errors fail closed without pull or save", async () => {
  const { stateDir, env, cleanup } = createStreamSshFixture();
  try {
    // Unexpected local inspect errors — INCLUDING ambiguous 'context ... not found' and unrelated daemon resource errors —
    // must fail closed on qualified path without triggering planned or actual docker pull!
    for (const errMsg of [
      "Error response from daemon: unexpected inspect error (permission/template)",
      'unable to resolve docker endpoint: context "review": context not found',
      "Error response from daemon: network review_net not found",
      "Error response from daemon: No such object: another:tag",
      "Error response from daemon: No such image: unrelated/repo:v9",
      "Error response from daemon: wrapper failed (No such image: opengent/gateway:v0.1.16)",
      "Error response from daemon: No such image: opengent/gateway:v0.1.16\nextra unexpected diagnostic line",
      "Error response from daemon: manifest for opengent/gateway:v0.1.16 not found: manifest unknown; permission denied",
      "Error response from daemon: image with reference opengent/gateway:v0.1.16 was found but does not match the specified platform: wanted linux/amd64, actual: linux/arm64; context failed",
      "Error response from daemon: image with reference opengent/gateway:v0.1.16 was found but does not match the specified platform: wanted linux/amd64, actual: linux/arm64 EXTRA junk",
    ]) {
      writeFileSync(join(stateDir, "local_inspect_force_err"), "1\n");
      writeFileSync(join(stateDir, "local_inspect_err_msg"), `${errMsg}\n`);
      writeFileSync(join(stateDir, "log.txt"), "");
      const unexpectedQualInspectDry = await spawnAsync(
        "bash",
        ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "--dry-run", "opengent/gateway:v0.1.16"],
        { cwd: root, env, encoding: "utf8" },
      );
      assert.equal(unexpectedQualInspectDry.status, 1, `expected dry-run failure for inspect stderr: ${errMsg}`);
      assert.match(unexpectedQualInspectDry.stderr, /inspect failed unexpectedly/);
      assert.equal(unexpectedQualInspectDry.stdout.includes("planned pull"), false);

      const unexpectedQualInspectLive = await spawnAsync(
        "bash",
        ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "opengent/gateway:v0.1.16"],
        { cwd: root, env, encoding: "utf8" },
      );
      assert.equal(unexpectedQualInspectLive.status, 1, `expected live failure for inspect stderr: ${errMsg}`);
      assert.match(unexpectedQualInspectLive.stderr, /inspect failed unexpectedly/);
      assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker pull"), false);
      assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save"), false);
    }
    writeFileSync(join(stateDir, "local_inspect_force_err"), "0\n");
  } finally {
    cleanup();
  }
});

test("stream-images-ssh.sh: malformed exit-0 local inspect output fails closed", async () => {
  const { stateDir, env, layerA, staleLayer, cleanup } = createStreamSshFixture();
  try {
    // Malformed, empty, unrecognized-architecture, or invalid-layer inspect responses that STILL exit 0
    // must fail closed without planning or executing docker pull or echoing raw unrecognized stdout!
    const inspectStdoutSentinel = "SYNTHETIC_INSPECT_STDOUT_MARKER_705";
    for (const badInspectOk of [
      "invalid-response",
      "",
      `${inspectStdoutSentinel}|${layerA}|application/vnd.oci.image.manifest.v1+json`,
      "arm64|not-a-valid-sha256-digest|application/vnd.oci.image.manifest.v1+json",
      "arm64||application/vnd.oci.image.manifest.v1+json",
      `arm64|${staleLayer}|application/vnd.oci.image.manifest.v1+json\nmalformed-second-line`,
      `arm 64|${staleLayer}|application/vnd.oci.image.manifest.v1+json`,
      `arm64|sha256:${"9".repeat(32)} ${"9".repeat(32)}|application/vnd.oci.image.manifest.v1+json`,
    ]) {
      writeFileSync(join(stateDir, "local_inspect_force_ok_raw"), "1\n");
      writeFileSync(join(stateDir, "local_inspect_ok_raw_msg"), `${badInspectOk}\n`);
      writeFileSync(join(stateDir, "log.txt"), "");
      const malformedInspectDry = await spawnAsync(
        "bash",
        ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "--dry-run", "opengent/gateway:v0.1.16"],
        { cwd: root, env, encoding: "utf8" },
      );
      assert.equal(malformedInspectDry.status, 1, `expected dry-run failure for malformed exit-0 inspect output: '${badInspectOk}'`);
      assert.equal(malformedInspectDry.stdout.includes("planned pull"), false);
      assert.equal(malformedInspectDry.stdout.includes(inspectStdoutSentinel), false);
      assert.equal(malformedInspectDry.stderr.includes(inspectStdoutSentinel), false);

      const malformedInspectLive = await spawnAsync(
        "bash",
        ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "opengent/gateway:v0.1.16"],
        { cwd: root, env, encoding: "utf8" },
      );
      assert.equal(malformedInspectLive.status, 1, `expected live failure for malformed exit-0 inspect output: '${badInspectOk}'`);
      assert.equal(malformedInspectLive.stdout.includes(inspectStdoutSentinel), false);
      assert.equal(malformedInspectLive.stderr.includes(inspectStdoutSentinel), false);
      const malformedLog = readFileSync(join(stateDir, "log.txt"), "utf8");
      assert.equal(malformedLog.includes("docker pull"), false, `malformed exit-0 inspect '${badInspectOk}' must never trigger docker pull`);
      assert.equal(malformedLog.includes("docker save"), false);
    }
    writeFileSync(join(stateDir, "local_inspect_force_ok_raw"), "0\n");
    writeFileSync(join(stateDir, "local_inspect_ok_raw_msg"), "\n");
  } finally {
    cleanup();
  }
});

test("stream-images-ssh.sh: pull-missing dry-run, pull failure redaction, and SSH BatchMode option ordering", async () => {
  const { stateDir, env, cleanup } = createStreamSshFixture();
  try {
    const missingVariant = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(missingVariant.status, 1, "missing linux/amd64 variant must not fall back to default arm64");
    assert.match(missingVariant.stderr, /refusing to stream/);

    const dryPlanned = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(dryPlanned.status, 0);
    assert.match(dryPlanned.stdout, /verified 0 local image\(s\), planned pull for 1 unverified image\(s\)/);

    // Failing docker pull must privately capture stdout/stderr, report an allowlisted category + underlying exit code,
    // normalize script exit status to 1, and never proceed to docker save or docker load!
    const pullOutSentinel = "SYNTHETIC_PULL_STDOUT_MARKER_701";
    const pullErrSentinel = "SYNTHETIC_PULL_STDERR_MARKER_702";
    writeFileSync(join(stateDir, "local_pull_rc"), "125\n");
    writeFileSync(join(stateDir, "local_pull_out_msg"), `registry helper banner ${pullOutSentinel}\n`);
    writeFileSync(join(stateDir, "local_pull_err_msg"), `Error response from daemon: unauthorized: authentication required (${pullErrSentinel})\n`);
    writeFileSync(join(stateDir, "log.txt"), "");
    const failedPull = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(failedPull.status, 1, `failing docker pull exiting 125 must normalize to exit 1, got ${failedPull.status}`);
    assert.match(failedPull.stderr, /docker pull failed.*category=registry_auth_or_access_denied, exit=125/);
    assert.equal(failedPull.stdout.includes(pullOutSentinel), false, "docker pull stdout leaked sensitive marker");
    assert.equal(failedPull.stderr.includes(pullOutSentinel), false);
    assert.equal(failedPull.stdout.includes(pullErrSentinel), false);
    assert.equal(failedPull.stderr.includes(pullErrSentinel), false, "docker pull stderr leaked sensitive marker");
    const failedPullLog = readFileSync(join(stateDir, "log.txt"), "utf8");
    assert.equal(failedPullLog.includes("docker save"), false);
    assert.equal(failedPullLog.includes("docker load"), false);
    writeFileSync(join(stateDir, "local_pull_rc"), "0\n");
    writeFileSync(join(stateDir, "local_pull_out_msg"), "\n");
    writeFileSync(join(stateDir, "local_pull_err_msg"), "\n");

    writeFileSync(join(stateDir, "ssh_argv.txt"), "");
    const pulled = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(pulled.status, 0, `expected pull-missing stream with matching RootFS.Layers to pass: ${pulled.stderr}`);
    assert.match(readFileSync(join(stateDir, "save_env.txt"), "utf8"), /COPYFILE_DISABLE=1/);
    assert.match(readFileSync(join(stateDir, "log.txt"), "utf8"), /docker save --platform linux\/amd64/);

    // Verify exact SSH argument boundaries and default '-o BatchMode=yes' across all 3 SSH invocations (probe, load, post-load inspect).
    const defaultSshCalls = readFileSync(join(stateDir, "ssh_argv.txt"), "utf8").trim().split("\n");
    assert.equal(defaultSshCalls.length, 3, `expected 3 SSH invocations, got:\n${defaultSshCalls.join("\n")}`);
    for (const line of defaultSshCalls) {
      assert.match(line, /^ssh \[-o\] \[BatchMode=yes\] \[ops@stream-host\.example\.invalid\] \[/);
    }

    // Explicit --ssh-opt overrides must appear BEFORE '-o BatchMode=yes' so OpenSSH first-match-wins honors user overrides.
    writeFileSync(join(stateDir, "ssh_argv.txt"), "");
    const overrideBatchMode = await spawnAsync(
      "bash",
      [
        "scripts/stream-images-ssh.sh",
        "--host",
        "ops@stream-host.example.invalid",
        "--ssh-opt",
        "-o",
        "--ssh-opt",
        "BatchMode=no",
        "opengent/gateway:v0.1.16",
      ],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(overrideBatchMode.status, 0, `expected explicit --ssh-opt BatchMode=no override to pass: ${overrideBatchMode.stderr}`);
    const overrideSshCalls = readFileSync(join(stateDir, "ssh_argv.txt"), "utf8").trim().split("\n");
    assert.equal(overrideSshCalls.length, 3);
    for (const line of overrideSshCalls) {
      assert.match(line, /^ssh \[-o\] \[BatchMode=no\] \[-o\] \[BatchMode=yes\] \[ops@stream-host\.example\.invalid\] \[/);
    }
  } finally {
    cleanup();
  }
});

test("stream-images-ssh.sh: independent pipeline failures and real remote POSIX sh pipeline", async () => {
  const { work, stateDir, remoteMockBin, env, cleanup } = createStreamSshFixture({ localAmd64Present: "1" });
  try {
    // Independent pipeline stage failures:
    // (1) Local docker save failing while remote docker load succeeds must classify as local_docker_save_failed (not SSH) and skip post-load inspect.
    const saveErrSentinel = "SYNTHETIC_LOCAL_SAVE_MARKER_703";
    writeFileSync(join(stateDir, "local_save_rc"), "42\n");
    writeFileSync(join(stateDir, "local_save_err_msg"), `local save daemon error (${saveErrSentinel})\n`);
    writeFileSync(join(stateDir, "ssh_argv.txt"), "");
    const failedLocalSave = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(failedLocalSave.status, 1);
    assert.match(failedLocalSave.stderr, /streaming docker save\/load pipeline failed.*category=local_docker_save_failed, exit=42/);
    assert.equal(failedLocalSave.stdout.includes(saveErrSentinel), false);
    assert.equal(failedLocalSave.stderr.includes(saveErrSentinel), false);
    assert.equal(
      readFileSync(join(stateDir, "ssh_argv.txt"), "utf8").includes("docker image inspect"),
      false,
      "post-load inspect must not run after local docker save failure",
    );
    writeFileSync(join(stateDir, "local_save_rc"), "0\n");
    writeFileSync(join(stateDir, "local_save_err_msg"), "\n");

    // (2) Local gzip compression failing must classify as local_gzip_failed, redact gzip stderr, clean RUN_TMPDIR, and skip post-load inspect.
    const realGzip = (await execFileAsync("bash", ["-c", "command -v gzip"], { env: cleanBaseEnv, encoding: "utf8" })).trim();
    const localGzipSentinel = "SYNTHETIC_LOCAL_GZIP_MARKER_706";
    const isolatedGzipTmp = mkdtempSync(join(work, "isolated-gzip-tmp-"));
    const badGzipBin = join(work, "bad-gzip-bin");
    mkdirSync(badGzipBin, { recursive: true });
    writeFileSync(
      join(badGzipBin, "gzip"),
      `#!/usr/bin/env bash
if [ "\${1:-}" = "-1" ]; then
  cat >/dev/null
  echo "local compressor error (${localGzipSentinel})" >&2
  exit 7
fi
exec "${realGzip}" "$@"
`,
      { mode: 0o755 },
    );
    writeFileSync(join(stateDir, "ssh_argv.txt"), "");
    const failedLocalGzip = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--compressor", "gzip", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: `${badGzipBin}:${env.PATH}`, TMPDIR: isolatedGzipTmp }, encoding: "utf8" },
    );
    assert.equal(failedLocalGzip.status, 1);
    assert.match(failedLocalGzip.stderr, /streaming docker save\/load pipeline failed.*category=local_gzip_failed, exit=7/);
    assert.equal(failedLocalGzip.stdout.includes(localGzipSentinel), false, "local gzip marker leaked on stdout");
    assert.equal(failedLocalGzip.stderr.includes(localGzipSentinel), false, "local gzip marker leaked on stderr");
    assert.deepEqual(readdirSync(isolatedGzipTmp), [], "leftover temp files after local gzip failure");
    assert.equal(readFileSync(join(stateDir, "ssh_argv.txt"), "utf8").includes("docker image inspect"), false);

    // (2b) Execute the actual remote POSIX sh pipeline ('gzip -dc | docker load'):
    // when remote gzip emits partial data + stderr marker and exits 1 while remote docker load exits 0,
    // the remote pipeline must propagate exit 1, redact the marker, and never run post-load inspect or report verified!
    const remoteGzipSentinel = "SYNTHETIC_REMOTE_GZIP_MARKER_707";
    writeFileSync(
      join(remoteMockBin, "docker"),
      `#!/bin/sh
cat >/dev/null
echo "Loaded image: opengent/gateway:v0.1.16"
exit 0
`,
      { mode: 0o755 },
    );
    writeFileSync(
      join(remoteMockBin, "gzip"),
      `#!/bin/sh
cat >/dev/null
printf 'partial-tar-payload'
echo "remote gzip corrupt stream (${remoteGzipSentinel})" >&2
exit 1
`,
      { mode: 0o755 },
    );
    writeFileSync(join(stateDir, "exec_real_remote_load"), "1\n");
    writeFileSync(join(stateDir, "ssh_argv.txt"), "");
    const failedRemoteDecompress = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(failedRemoteDecompress.status, 1, "remote gzip exit 1 must fail even when remote docker load returns 0");
    assert.match(failedRemoteDecompress.stderr, /streaming docker save\/load pipeline failed.*exit=1/);
    assert.equal(/verified .* image\(s\) loaded/.test(failedRemoteDecompress.stdout), false);
    assert.equal(failedRemoteDecompress.stdout.includes(remoteGzipSentinel), false);
    assert.equal(failedRemoteDecompress.stderr.includes(remoteGzipSentinel), false);
    assert.equal(readFileSync(join(stateDir, "ssh_argv.txt"), "utf8").includes("docker image inspect"), false);

    // Real remote POSIX sh pipeline with real gzip -dc and mock docker load exiting 0 must succeed end-to-end.
    rmSync(join(remoteMockBin, "gzip"), { force: true });
    const okRealRemotePipeline = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(okRealRemotePipeline.status, 0, `real remote POSIX sh pipeline should pass: ${okRealRemotePipeline.stderr}`);
    assert.match(okRealRemotePipeline.stdout, /verified 1 linux\/amd64 image\(s\) loaded/);
    writeFileSync(join(stateDir, "exec_real_remote_load"), "0\n");

    // (3) Remote gzip missing (exit 127) must classify as remote_gzip_unavailable (not remote_docker_unavailable) and skip post-load inspect.
    writeFileSync(join(stateDir, "remote_load_rc"), "127\n");
    writeFileSync(join(stateDir, "remote_load_stderr"), "bash: line 1: gzip: command not found\n");
    writeFileSync(join(stateDir, "ssh_argv.txt"), "");
    const missingRemoteGzip = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(missingRemoteGzip.status, 1);
    assert.match(missingRemoteGzip.stderr, /streaming docker save\/load pipeline failed.*category=remote_gzip_unavailable, exit=127/);
    assert.equal(readFileSync(join(stateDir, "ssh_argv.txt"), "utf8").includes("docker image inspect"), false);
    writeFileSync(join(stateDir, "remote_load_rc"), "0\n");
    writeFileSync(join(stateDir, "remote_load_stderr"), "\n");
  } finally {
    cleanup();
  }
});

test("stream-images-ssh.sh: zstd/pigz/gzip compressor negotiation, real probe parsing, SIGPIPE classification, and isolated PATH", async () => {
  const { work, binDir, stateDir, remoteMockBin, env, cleanup } = createStreamSshFixture({ localAmd64Present: "1" });
  try {
    // Reject unsupported --compressor values before touching SSH/Docker.
    const badCodec = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--compressor", "lz4", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(badCodec.status, 2);
    assert.match(badCodec.stderr, /unsupported --compressor value/);

    // Build truly isolated POSIX-only tool directory (excluding host zstd & pigz) so auto-negotiation tests are deterministic.
    const posixBin = join(work, "posix-only-bin");
    mkdirSync(posixBin, { recursive: true });
    for (const tool of ["bash", "sh", "cat", "rm", "mktemp", "chmod", "sed", "tr", "gzip", "head", "yes", "env", "wc"]) {
      const resolved = (await execFileAsync("bash", ["-c", `command -v ${tool}`], { env: cleanBaseEnv, encoding: "utf8" })).trim();
      symlinkSync(resolved, join(posixBin, tool));
    }
    const baseIsolatedPath = `${binDir}:${posixBin}`;

    // Execute the ACTUAL remote POSIX sh probe body against mocked remote docker + zstd across edge cases.
    writeFileSync(join(stateDir, "exec_real_remote_probe"), "1\n");
    writeFileSync(
      join(remoteMockBin, "zstd"),
      `#!/bin/sh
if [ "\${1:-}" = "-dc" ]; then
  cat
  exit 0
fi
exit 0
`,
      { mode: 0o755 },
    );
    for (const [label, payload, expectStatus, expectZstd] of [
      ["lf", "x86_64\n", 0, true],
      ["crlf", "x86_64\r\n", 0, true],
      ["trailing_blank_line", "x86_64\n\n", 1, false],
      ["motd_prefix", "Welcome MOTD\nx86_64\n", 1, false],
    ]) {
      const payloadHex = Buffer.from(payload, "utf8").toString("hex");
      writeFileSync(
        join(remoteMockBin, "docker"),
        `#!/bin/sh
"${process.execPath}" -e 'process.stdout.write(Buffer.from("${payloadHex}", "hex"))'
exit 0
`,
        { mode: 0o755 },
      );
      const probeRes = await spawnAsync(
        "bash",
        ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--compressor", "gzip", "--dry-run", "opengent/gateway:v0.1.16"],
        { cwd: root, env: { ...env, PATH: baseIsolatedPath }, encoding: "utf8" },
      );
      assert.equal(probeRes.status, expectStatus, `real remote probe (${label}) status=${probeRes.status}: ${probeRes.stderr}`);
      if (expectStatus === 0 && expectZstd) {
        assert.match(probeRes.stdout, /linux\/amd64/);
      }
    }

    // Reject unknown codec sentinel token (fail closed).
    writeFileSync(join(stateDir, "exec_real_remote_probe"), "0\n");
    writeFileSync(join(stateDir, "remote_arch"), "x86_64\n__OG_CODEC__:lz4\n");
    const badProbeCodec = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: baseIsolatedPath }, encoding: "utf8" },
    );
    assert.equal(badProbeCodec.status, 1);
    assert.match(badProbeCodec.stderr, /unsupported remote Docker architecture/);

    // Prepare separate mock dirs for zstd-only and pigz-only to test each capability independently.
    const zstdOnlyBin = join(work, "zstd-only-bin");
    const pigzOnlyBin = join(work, "pigz-only-bin");
    const compLog = join(work, "comp.log");
    mkdirSync(zstdOnlyBin, { recursive: true });
    mkdirSync(pigzOnlyBin, { recursive: true });
    writeFileSync(
      join(zstdOnlyBin, "zstd"),
      `#!/usr/bin/env bash
echo "local-zstd $*" >> "${compLog}"
if [ "\${MOCK_ZSTD_FAIL:-0}" = "1" ]; then
  echo "local zstd err (\${MOCK_ZSTD_SENTINEL:-})" >&2
  exit 9
fi
cat
`,
      { mode: 0o755 },
    );
    writeFileSync(
      join(pigzOnlyBin, "pigz"),
      `#!/usr/bin/env bash
echo "local-pigz $*" >> "${compLog}"
if [ "\${MOCK_PIGZ_FAIL:-0}" = "1" ]; then
  echo "local pigz err (\${MOCK_PIGZ_SENTINEL:-})" >&2
  exit 8
fi
exec gzip "$@"
`,
      { mode: 0o755 },
    );
    writeFileSync(
      join(remoteMockBin, "docker"),
      `#!/bin/sh
cat >/dev/null
echo "Loaded image: opengent/gateway:v0.1.16"
exit 0
`,
      { mode: 0o755 },
    );

    // (1) Auto-negotiation: no local zstd/pigz -> gzip; local pigz only -> pigz; local zstd + remote zstd -> zstd; local zstd + remote gzip -> gzip (when pigz absent).
    writeFileSync(join(stateDir, "remote_arch"), "x86_64\n__OG_CODEC__:zstd\n");
    const autoGzipOnly = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: baseIsolatedPath }, encoding: "utf8" },
    );
    assert.equal(autoGzipOnly.status, 0, autoGzipOnly.stderr);
    assert.match(autoGzipOnly.stdout, /compressor=gzip/);

    writeFileSync(join(stateDir, "exec_real_remote_load"), "1\n");
    writeFileSync(compLog, "");
    const autoZstd = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: `${zstdOnlyBin}:${baseIsolatedPath}` }, encoding: "utf8" },
    );
    assert.equal(autoZstd.status, 0, autoZstd.stderr);
    assert.match(autoZstd.stdout, /compressor=zstd/);
    assert.match(autoZstd.stdout, /verified 1 linux\/amd64 image\(s\) loaded/);
    assert.match(readFileSync(compLog, "utf8"), /local-zstd -T0 -3 -q -c/);

    writeFileSync(join(stateDir, "remote_arch"), "x86_64\n__OG_CODEC__:gzip\n");
    const autoZstdRemoteAbsentNoPigz = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: `${zstdOnlyBin}:${baseIsolatedPath}` }, encoding: "utf8" },
    );
    assert.equal(autoZstdRemoteAbsentNoPigz.status, 0, autoZstdRemoteAbsentNoPigz.stderr);
    assert.match(autoZstdRemoteAbsentNoPigz.stdout, /compressor=gzip/);

    writeFileSync(compLog, "");
    const autoPigz = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: `${pigzOnlyBin}:${zstdOnlyBin}:${baseIsolatedPath}` }, encoding: "utf8" },
    );
    assert.equal(autoPigz.status, 0, autoPigz.stderr);
    assert.match(autoPigz.stdout, /compressor=pigz/);
    assert.match(readFileSync(compLog, "utf8"), /local-pigz -1/);

    // (2) Explicit --compressor zstd must fail BEFORE streaming/pulling when remote probe reports zstd absent (__OG_CODEC__:gzip).
    writeFileSync(join(stateDir, "remote_arch"), "x86_64\n__OG_CODEC__:gzip\n");
    const explicitZstdRemoteAbsent = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--compressor", "zstd", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: `${zstdOnlyBin}:${baseIsolatedPath}` }, encoding: "utf8" },
    );
    assert.equal(explicitZstdRemoteAbsent.status, 1);
    assert.match(explicitZstdRemoteAbsent.stderr, /category=remote_zstd_unavailable/);

    // Legacy 1-field probe (unknown remote zstd status) permits explicit --compressor zstd and relies on runtime failure classification.
    writeFileSync(join(stateDir, "remote_arch"), "x86_64\n");
    const legacyExplicitZstdDry = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--compressor", "zstd", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: `${zstdOnlyBin}:${baseIsolatedPath}` }, encoding: "utf8" },
    );
    assert.equal(legacyExplicitZstdDry.status, 0, legacyExplicitZstdDry.stderr);
    assert.match(legacyExplicitZstdDry.stdout, /compressor=zstd/);

    // (3) Large (>512KB) stream upstream SIGPIPE (141) must NOT mask real downstream failure in local zstd, local pigz, SSH 255, remote zstd 127, or remote load failure.
    writeFileSync(join(stateDir, "local_save_large"), "1\n");
    writeFileSync(join(stateDir, "remote_arch"), "x86_64\n__OG_CODEC__:zstd\n");

    const zstdSentinel = "SYNTHETIC_LOCAL_ZSTD_MARKER_801";
    const failLocalZstdEarly = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      {
        cwd: root,
        env: { ...env, PATH: `${zstdOnlyBin}:${baseIsolatedPath}`, MOCK_ZSTD_FAIL: "1", MOCK_ZSTD_SENTINEL: zstdSentinel },
        encoding: "utf8",
      },
    );
    assert.equal(failLocalZstdEarly.status, 1);
    assert.match(failLocalZstdEarly.stderr, /category=local_zstd_failed, exit=9/);
    assert.equal(failLocalZstdEarly.stderr.includes(zstdSentinel), false);

    const pigzSentinel = "SYNTHETIC_LOCAL_PIGZ_MARKER_803";
    const failLocalPigzEarly = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--compressor", "pigz", "opengent/gateway:v0.1.16"],
      {
        cwd: root,
        env: { ...env, PATH: `${pigzOnlyBin}:${baseIsolatedPath}`, MOCK_PIGZ_FAIL: "1", MOCK_PIGZ_SENTINEL: pigzSentinel },
        encoding: "utf8",
      },
    );
    assert.equal(failLocalPigzEarly.status, 1);
    assert.match(failLocalPigzEarly.stderr, /category=local_pigz_failed, exit=8/);
    assert.equal(failLocalPigzEarly.stderr.includes(pigzSentinel), false);

    // Downstream SSH exit 255 / remote zstd 127 / remote load exit 1 with early stdin close -> upstream SIGPIPE (141) must yield downstream category.
    writeFileSync(join(stateDir, "exec_real_remote_load"), "0\n");
    writeFileSync(join(stateDir, "remote_load_exit_early"), "1\n");

    writeFileSync(join(stateDir, "remote_load_rc"), "255\n");
    writeFileSync(join(stateDir, "remote_load_stderr"), "ssh transport dropped\n");
    const ssh255Early = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--compressor", "zstd", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: `${zstdOnlyBin}:${baseIsolatedPath}` }, encoding: "utf8" },
    );
    assert.equal(ssh255Early.status, 1);
    assert.match(ssh255Early.stderr, /category=ssh_failed, exit=255/);

    writeFileSync(join(stateDir, "remote_load_rc"), "127\n");
    writeFileSync(join(stateDir, "remote_load_stderr"), "sh: 1: zstd: not found\n");
    const missingRemoteZstdEarly = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--compressor", "zstd", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: `${zstdOnlyBin}:${baseIsolatedPath}` }, encoding: "utf8" },
    );
    assert.equal(missingRemoteZstdEarly.status, 1);
    assert.match(missingRemoteZstdEarly.stderr, /category=remote_zstd_unavailable, exit=127/);

    writeFileSync(join(stateDir, "remote_load_rc"), "1\n");
    writeFileSync(join(stateDir, "remote_load_stderr"), "open /var/lib/docker: no space left on device\n");
    const remoteLoadFailEarly = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--compressor", "zstd", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: `${zstdOnlyBin}:${baseIsolatedPath}` }, encoding: "utf8" },
    );
    assert.equal(remoteLoadFailEarly.status, 1);
    assert.match(remoteLoadFailEarly.stderr, /category=remote_load_failed, exit=1/);

    writeFileSync(join(stateDir, "local_save_large"), "0\n");
    writeFileSync(join(stateDir, "remote_load_exit_early"), "0\n");
    writeFileSync(join(stateDir, "remote_load_rc"), "0\n");
    writeFileSync(join(stateDir, "remote_load_stderr"), "\n");

    // (4) Remote zstd exit-1 in real remote POSIX pipeline fails closed even if remote docker load exits 0.
    writeFileSync(join(stateDir, "exec_real_remote_load"), "1\n");
    const remoteZstdSentinel = "SYNTHETIC_REMOTE_ZSTD_MARKER_802";
    writeFileSync(
      join(remoteMockBin, "zstd"),
      `#!/bin/sh
cat >/dev/null
echo "remote zstd error (${remoteZstdSentinel})" >&2
exit 1
`,
      { mode: 0o755 },
    );
    const failRemoteZstd = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: `${zstdOnlyBin}:${baseIsolatedPath}` }, encoding: "utf8" },
    );
    assert.equal(failRemoteZstd.status, 1);
    assert.match(failRemoteZstd.stderr, /category=remote_load_failed, exit=1/);
    assert.equal(failRemoteZstd.stderr.includes(remoteZstdSentinel), false);
    assert.equal(/verified .* image\(s\) loaded/.test(failRemoteZstd.stdout), false);

    // (5) Explicit --compressor gzip overrides zstd/pigz availability.
    writeFileSync(join(stateDir, "remote_arch"), "x86_64\n__OG_CODEC__:zstd\n");
    const forcedGzip = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--compressor", "gzip", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env: { ...env, PATH: `${zstdOnlyBin}:${pigzOnlyBin}:${baseIsolatedPath}` }, encoding: "utf8" },
    );
    assert.equal(forcedGzip.status, 0, forcedGzip.stderr);
    assert.match(forcedGzip.stdout, /compressor=gzip/);
  } finally {
    cleanup();
  }
});

test("stream-images-ssh.sh: SIGTERM interruption cleanup across probe, load, and post-load inspect", async () => {
  const { work, stateDir, env, cleanup } = createStreamSshFixture({ localAmd64Present: "1" });
  try {
    // SIGTERM interruption during probe, streaming load, and post-load inspect must remove RUN_TMPDIR and all secret-bearing temp files!
    for (const stage of ["probe", "load", "post"]) {
      const isolatedTmp = mkdtempSync(join(work, `isolated-tmp-${stage}-`));
      const interruptSentinel = `SYNTHETIC_INTERRUPT_${stage.toUpperCase()}_MARKER_704`;
      writeFileSync(join(stateDir, "interrupt_stage"), `${stage}\n`);
      writeFileSync(join(stateDir, "interrupt_marker"), `proxy diagnostic ${interruptSentinel}\n`);
      const interrupted = await spawnAsync(
        "/bin/bash",
        [
          "-c",
          'printf "%s\\n" "$$" > "$1"; shift; exec /bin/bash "$@"',
          "_",
          join(stateDir, "target_script_pid"),
          "scripts/stream-images-ssh.sh",
          "--host",
          "ops@stream-host.example.invalid",
          "opengent/gateway:v0.1.16",
        ],
        { cwd: root, env: { ...env, TMPDIR: isolatedTmp }, encoding: "utf8" },
      );
      assert.equal(
        interrupted.signal === "SIGTERM" || interrupted.status === 143,
        true,
        `expected SIGTERM termination on '${stage}' interruption, got status=${interrupted.status} signal=${interrupted.signal}`,
      );
      assert.deepEqual(
        readdirSync(isolatedTmp),
        [],
        `leftover temporary files remained in TMPDIR after SIGTERM during '${stage}'`,
      );
      assert.equal((interrupted.stdout || "").includes(interruptSentinel), false);
      assert.equal((interrupted.stderr || "").includes(interruptSentinel), false);
    }
    writeFileSync(join(stateDir, "interrupt_stage"), "none\n");
    writeFileSync(join(stateDir, "interrupt_marker"), "\n");
  } finally {
    cleanup();
  }
});

test("stream-images-ssh.sh: bare repo normalization, post-load inspect guards, and RootFS.Layers verification", async () => {
  const { stateDir, env, layerA, layerB, staleLayer, cleanup } = createStreamSshFixture({ localAmd64Present: "1" });
  try {
    // Bare untagged repositories (including registry:port/repo) must normalize to :latest so docker save never exports all tags.
    writeFileSync(join(stateDir, "log.txt"), "");
    const bareRepoOk = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway", "localhost:5000/opengent/server"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(bareRepoOk.status, 0, `expected bare repo normalization to :latest to pass: ${bareRepoOk.stderr}`);
    const bareLog = readFileSync(join(stateDir, "log.txt"), "utf8");
    assert.match(
      bareLog,
      /^docker save --platform linux\/amd64 opengent\/gateway:latest localhost:5000\/opengent\/server:latest$/m,
      `bare repositories must never reach docker save untagged:\n${bareLog}`,
    );

    writeFileSync(join(stateDir, "remote_loaded_layers"), "\n");
    const emptyRemoteLayers = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(emptyRemoteLayers.status, 1, "empty remote RootFS.Layers must fail");
    assert.match(emptyRemoteLayers.stderr, /missing or invalid RootFS\.Layers/);

    writeFileSync(join(stateDir, "remote_loaded_layers"), `${layerA},${layerB}\n`);
    const loadOutSentinel = "SYNTHETIC_LOAD_STDOUT_MARKER_333";
    const loadErrSentinel = "SYNTHETIC_LOAD_STDERR_MARKER_444";
    writeFileSync(join(stateDir, "remote_load_rc"), "255\n");
    writeFileSync(join(stateDir, "remote_load_stdout"), `proxy banner ${loadOutSentinel}\n`);
    writeFileSync(join(stateDir, "remote_load_stderr"), `ssh proxy Permission denied (${loadErrSentinel})\n`);
    const failedLoadStream = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(failedLoadStream.status, 1, "failing SSH docker load must exit 1");
    assert.match(failedLoadStream.stderr, /streaming docker save\/load pipeline failed.*category=ssh_auth_or_permission_denied.*exit=255/);
    assert.equal(failedLoadStream.stdout.includes(loadOutSentinel), false, "load stdout leaked proxy credential");
    assert.equal(failedLoadStream.stderr.includes(loadOutSentinel), false);
    assert.equal(failedLoadStream.stdout.includes(loadErrSentinel), false);
    assert.equal(failedLoadStream.stderr.includes(loadErrSentinel), false, "load stderr leaked proxy credential");

    // Even when docker load exits 0, noisy SSH load stdout/stderr must never leak to terminal output.
    writeFileSync(join(stateDir, "remote_load_rc"), "0\n");
    const quietLoadOk = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(quietLoadOk.status, 0);
    assert.equal(quietLoadOk.stdout.includes(loadOutSentinel), false);
    assert.equal(quietLoadOk.stderr.includes(loadErrSentinel), false);
    writeFileSync(join(stateDir, "remote_load_stdout"), "Loaded image: opengent/gateway:v0.1.16\n");
    writeFileSync(join(stateDir, "remote_load_stderr"), "\n");

    const postInspectSentinel = "SYNTHETIC_POST_INSPECT_MARKER_555";
    writeFileSync(join(stateDir, "remote_inspect_rc"), "255\n");
    writeFileSync(join(stateDir, "remote_inspect_err_msg"), `Permission denied (${postInspectSentinel})\n`);
    const remoteInspectFail = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(remoteInspectFail.status, 1, "remote post-load inspect non-zero exit must fail");
    assert.match(remoteInspectFail.stderr, /remote post-load docker image inspect failed.*category=ssh_auth_or_permission_denied.*exit=255/);
    assert.equal(remoteInspectFail.stdout.includes(postInspectSentinel), false);
    assert.equal(remoteInspectFail.stderr.includes(postInspectSentinel), false);
    writeFileSync(join(stateDir, "remote_inspect_rc"), "0\n");
    writeFileSync(join(stateDir, "remote_inspect_err_msg"), "\n");

    // Malformed / banner post-load stdout must be rejected as 'unrecognized' without interpolating the raw banner!
    const bannerSentinel = "SYNTHETIC_BANNER_MARKER_666";
    writeFileSync(join(stateDir, "remote_loaded_arch"), `${bannerSentinel}\n`);
    const bannerPostLoad = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(bannerPostLoad.status, 1);
    assert.match(bannerPostLoad.stderr, /expected arch 'amd64', got 'unrecognized'/);
    assert.equal(bannerPostLoad.stdout.includes(bannerSentinel), false);
    assert.equal(bannerPostLoad.stderr.includes(bannerSentinel), false);

    // Multi-line or embedded-whitespace remote post-load inspect output must fail closed rather than truncating via head -n 1.
    for (const badRemoteLoadedArch of [`amd64|${layerA},${layerB}\nextra-line`, "amd 64"]) {
      writeFileSync(join(stateDir, "remote_loaded_arch"), `${badRemoteLoadedArch}\n`);
      const multilinePostLoad = await spawnAsync(
        "bash",
        ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
        { cwd: root, env, encoding: "utf8" },
      );
      assert.equal(multilinePostLoad.status, 1);
      assert.match(multilinePostLoad.stderr, /malformed multi-line or whitespace-containing inspect output/);
    }
    writeFileSync(join(stateDir, "remote_loaded_arch"), "amd64\n");

    writeFileSync(join(stateDir, "local_amd64_layers"), "\n");
    const emptyLocalLayers = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(emptyLocalLayers.status, 1, "empty local RootFS.Layers must fail before streaming");
    assert.match(emptyLocalLayers.stderr, /local image .* missing or invalid RootFS\.Layers/);
    writeFileSync(join(stateDir, "local_amd64_layers"), `${layerA},${layerB}\n`);

    writeFileSync(join(stateDir, "remote_loaded_layers"), `${staleLayer}\n`);
    const mismatchedLayers = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(mismatchedLayers.status, 1, "mismatched remote RootFS.Layers must fail");
    assert.match(mismatchedLayers.stderr, /RootFS\.Layers mismatch/);
  } finally {
    cleanup();
  }
});

test("stream-images-ssh.sh: legacy Docker API capability guards and storage backend classification", async () => {
  const { stateDir, env, layerA, layerB, staleLayer, cleanup } = createStreamSshFixture({ localAmd64Present: "1" });
  try {
    // Inspect --platform unsupported while save --platform IS supported must STILL reject an OCI index at inspect time,
    // INCLUDING when default arch (arm64) mismatches target arch (amd64) under --pull-missing --dry-run and --pull-missing!
    writeFileSync(join(stateDir, "remote_loaded_layers"), `${layerA},${layerB}\n`);
    writeFileSync(join(stateDir, "inspect_supports_platform"), "0\n");
    writeFileSync(join(stateDir, "save_supports_platform"), "1\n");
    writeFileSync(join(stateDir, "local_default_arch"), "arm64\n");
    writeFileSync(join(stateDir, "local_default_layers"), `${staleLayer}\n`);
    writeFileSync(join(stateDir, "log.txt"), "");
    const mismatchedArchIndexPullDry = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(mismatchedArchIndexPullDry.status, 1, "unqualified arm64 OCI index against amd64 target must fail even with --pull-missing --dry-run");
    assert.match(mismatchedArchIndexPullDry.stderr, /refusing unverified multi-platform index image/);
    assert.equal(mismatchedArchIndexPullDry.stdout.includes("planned pull"), false);

    const mismatchedArchIndexPullLive = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(mismatchedArchIndexPullLive.status, 1, "unqualified arm64 OCI index must fail before docker pull/save");
    assert.match(mismatchedArchIndexPullLive.stderr, /refusing unverified multi-platform index image/);
    const mismatchLog = readFileSync(join(stateDir, "log.txt"), "utf8");
    assert.equal(mismatchLog.includes("docker pull"), false);
    assert.equal(mismatchLog.includes("docker save --platform"), false);
    assert.equal(mismatchLog.includes("docker load"), false);

    writeFileSync(join(stateDir, "local_default_arch"), "amd64\n");
    writeFileSync(join(stateDir, "local_default_layers"), `${layerA},${layerB}\n`);
    const multiIndexDryNoInspectPlat = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(multiIndexDryNoInspectPlat.status, 1, "unqualified inspect of multi-platform index must fail even in --dry-run");
    assert.match(multiIndexDryNoInspectPlat.stderr, /refusing unverified multi-platform index image/);

    const multiIndexLiveNoInspectPlat = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(multiIndexLiveNoInspectPlat.status, 1, "unqualified inspect of multi-platform index must fail before docker save --platform");
    assert.match(multiIndexLiveNoInspectPlat.stderr, /refusing unverified multi-platform index image/);

    // Daemon API 1.48: supports save --platform & .Descriptor.MediaType, but NOT inspect --platform (requires 1.49).
    // Multi-platform OCI index must be refused (including mismatched arch + --pull-missing --dry-run); single-platform manifest passes.
    writeFileSync(join(stateDir, "inspect_supports_platform"), "1\n");
    writeFileSync(join(stateDir, "daemon_api_version"), "1.48\n");
    writeFileSync(join(stateDir, "local_default_arch"), "arm64\n");
    const api148MismatchIndex = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(api148MismatchIndex.status, 1);
    assert.match(api148MismatchIndex.stderr, /refusing unverified multi-platform index image/);

    writeFileSync(join(stateDir, "local_default_arch"), "amd64\n");
    writeFileSync(join(stateDir, "local_mediatype"), "application/vnd.oci.image.manifest.v1+json\n");
    const api148SingleManifest = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(api148SingleManifest.status, 0, `expected daemon API 1.48 single-platform manifest to pass: ${api148SingleManifest.stderr}`);

    // Daemon API 1.43 (< 1.48): neither inspect --platform nor save --platform nor .Descriptor exist!
    // Containerd store (real daemons report Driver=overlayfs with io.containerd.snapshotter.v1) must be refused;
    // classic store single-platform passes without save --platform.
    writeFileSync(join(stateDir, "daemon_api_version"), "1.43\n");
    writeFileSync(join(stateDir, "local_driver_info"), 'overlayfs|[["driver-type","io.containerd.snapshotter.v1"]]\n');
    writeFileSync(join(stateDir, "local_default_arch"), "arm64\n");
    writeFileSync(join(stateDir, "log.txt"), "");
    const api143ContainerdRefused = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(api143ContainerdRefused.status, 1, "daemon API 1.43 with containerd store must fail closed");
    assert.match(api143ContainerdRefused.stderr, /refusing unverifiable containerd-store image/);

    writeFileSync(join(stateDir, "local_driver_info"), 'overlay2|[["Backing Filesystem","extfs"]]\n');
    writeFileSync(join(stateDir, "local_default_arch"), "amd64\n");
    writeFileSync(join(stateDir, "log.txt"), "");
    const api143ClassicOk = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(api143ClassicOk.status, 0, `expected daemon API 1.43 classic store to fall back to unqualified save and pass: ${api143ClassicOk.stderr}`);
    const api143Log = readFileSync(join(stateDir, "log.txt"), "utf8");
    assert.match(api143Log, /^docker save opengent\/gateway:v0\.1\.16$/m, "API 1.43 must not pass --platform to docker save");

    // Failed, partial-stdout+nonzero, or empty local docker info must mark storage backend 'unknown' and fail closed on API 1.43!
    writeFileSync(join(stateDir, "local_info_rc"), "1\n");
    writeFileSync(join(stateDir, "log.txt"), "");
    const api143PartialFailedInfo = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(api143PartialFailedInfo.status, 1, "failed docker info with classic partial stdout must not permit unqualified export");
    assert.match(api143PartialFailedInfo.stderr, /refusing unverifiable unknown-store image/);
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save opengent"), false);

    writeFileSync(join(stateDir, "local_info_rc"), "0\n");
    for (const badStoreInfo of [
      "",
      "overlayfs|null",
      "overlay2|null",
      'unknownfs|[["k","v"]]',
      "overlay2|[[invalid]]",
      "overlay2|[[]]",
      'overlay2|[["","extfs"]]',
      'overlay2|[["k",""]]',
      // Drivers reporting empty DriverStatus values (e.g. devicemapper ["Metadata file",""]) deliberately classify as unknown and fail closed.
      'devicemapper|[["Metadata file",""]]',
      'overlay2|[["key","a\\q"]]',
      'overlay2|[["key","a\\u00"]]',
      'overlay2|[["key","\\u0020"]]',
      'overlay2|[["key","   "]]',
      'overlay2|[["only_one"]]',
      'overlay2|[["Backing Filesystem","extfs"',
    ]) {
      writeFileSync(join(stateDir, "local_driver_info"), `${badStoreInfo}\n`);
      writeFileSync(join(stateDir, "log.txt"), "");
      const api143BadStore = await spawnAsync(
        "bash",
        ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
        { cwd: root, env, encoding: "utf8" },
      );
      assert.equal(api143BadStore.status, 1, `unrecognized/malformed store '${badStoreInfo}' must not permit unqualified export`);
      assert.match(api143BadStore.stderr, /refusing unverifiable unknown-store image/);
      assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save opengent"), false);
    }
  } finally {
    cleanup();
  }
});

test("stream-images-ssh.sh: API 1.43 unqualified inspect errors, version/info parsing, and descriptor guards", async () => {
  const { stateDir, env, layerA, layerB, staleLayer, cleanup } = createStreamSshFixture({ localAmd64Present: "1" });
  try {
    writeFileSync(join(stateDir, "daemon_api_version"), "1.43\n");
    writeFileSync(join(stateDir, "local_default_arch"), "amd64\n");
    writeFileSync(join(stateDir, "local_default_layers"), `${layerA},${layerB}\n`);
    // Unexpected unqualified inspect errors — including 'context ... not found' and unrelated object names — on API 1.43 classic store must fail closed without pulling!
    writeFileSync(join(stateDir, "local_driver_info"), 'overlay2|[["Backing Filesystem","extfs"]]\n');
    for (const unqualErr of [
      'unable to resolve docker endpoint: context "review": context not found',
      "Error response from daemon: No such object: another:tag",
      "Error response from daemon: wrapper failed (No such image: opengent/gateway:v0.1.16)",
      "Error response from daemon: manifest for opengent/gateway:v0.1.16 not found: manifest unknown; permission denied",
      "Error response from daemon: image with reference opengent/gateway:v0.1.16 was found but does not match the specified platform: wanted linux/amd64, actual: linux/arm64; context failed",
    ]) {
      writeFileSync(join(stateDir, "local_inspect_force_err"), "1\n");
      writeFileSync(join(stateDir, "local_inspect_err_msg"), `${unqualErr}\n`);
      writeFileSync(join(stateDir, "log.txt"), "");
      const api143UnexpectedInspectDry = await spawnAsync(
        "bash",
        ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "--dry-run", "opengent/gateway:v0.1.16"],
        { cwd: root, env, encoding: "utf8" },
      );
      assert.equal(api143UnexpectedInspectDry.status, 1);
      assert.match(api143UnexpectedInspectDry.stderr, /inspect failed unexpectedly/);
      assert.equal(api143UnexpectedInspectDry.stdout.includes("planned pull"), false);

      const api143UnexpectedInspectLive = await spawnAsync(
        "bash",
        ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "opengent/gateway:v0.1.16"],
        { cwd: root, env, encoding: "utf8" },
      );
      assert.equal(api143UnexpectedInspectLive.status, 1);
      assert.match(api143UnexpectedInspectLive.stderr, /inspect failed unexpectedly/);
      assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker pull"), false);
      assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save opengent"), false);
    }
    writeFileSync(join(stateDir, "local_inspect_force_err"), "0\n");

    // Multi-line exit-0 unqualified inspect output on API 1.43 classic store must also fail closed without planning or running docker pull!
    writeFileSync(join(stateDir, "local_inspect_force_ok_raw"), "1\n");
    writeFileSync(join(stateDir, "local_inspect_ok_raw_msg"), `arm64|${staleLayer}|\nextra-corrupt-line\n`);
    writeFileSync(join(stateDir, "log.txt"), "");
    const api143MultilineInspectDry = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(api143MultilineInspectDry.status, 1);
    assert.equal(api143MultilineInspectDry.stdout.includes("planned pull"), false);
    const api143MultilineInspectLive = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(api143MultilineInspectLive.status, 1);
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker pull"), false);
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save"), false);
    writeFileSync(join(stateDir, "local_inspect_force_ok_raw"), "0\n");
    writeFileSync(join(stateDir, "local_inspect_ok_raw_msg"), "\n");

    // Modern qualified path (daemon API 1.51 + CLI --platform on both inspect and save) continues to work even if docker info fails.
    writeFileSync(join(stateDir, "daemon_api_version"), "1.51\n");
    writeFileSync(join(stateDir, "inspect_supports_platform"), "1\n");
    writeFileSync(join(stateDir, "save_supports_platform"), "1\n");
    writeFileSync(join(stateDir, "local_info_rc"), "1\n");
    const modernQualifiedUnknownStoreOk = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(
      modernQualifiedUnknownStoreOk.status,
      0,
      `modern qualified inspect+save path should remain operational when docker info fails: ${modernQualifiedUnknownStoreOk.stderr}`,
    );
    writeFileSync(join(stateDir, "local_info_rc"), "0\n");

    // Modern daemon (1.51) with older CLI whose save lacks --platform must still reject multi-platform index at save guard.
    writeFileSync(join(stateDir, "daemon_api_version"), "1.51\n");
    writeFileSync(join(stateDir, "inspect_supports_platform"), "1\n");
    writeFileSync(join(stateDir, "save_supports_platform"), "0\n");
    writeFileSync(join(stateDir, "local_mediatype"), "application/vnd.oci.image.index.v1+json\n");
    const multiIndexNoSavePlat = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(multiIndexNoSavePlat.status, 1, "unqualified docker save must refuse multi-platform index");
    assert.match(multiIndexNoSavePlat.stderr, /refusing unqualified 'docker save' for multi-platform index/);

    // Partial failed 'docker version' (printing 1.51 then exiting 1) or malformed/multiline version output
    // must NOT grant platform capabilities!
    writeFileSync(join(stateDir, "save_supports_platform"), "1\n");
    writeFileSync(join(stateDir, "local_driver_info"), 'overlayfs|[["driver-type","io.containerd.snapshotter.v1"]]\n');
    writeFileSync(join(stateDir, "local_default_arch"), "amd64\n");
    writeFileSync(join(stateDir, "local_default_layers"), `${layerA},${layerB}\n`);
    writeFileSync(join(stateDir, "local_version_rc"), "1\n");
    writeFileSync(join(stateDir, "log.txt"), "");
    const failedVersionProbe = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(failedVersionProbe.status, 1, "failed docker version probe printing 1.51 must not grant platform capabilities");
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save"), false);
    writeFileSync(join(stateDir, "local_version_rc"), "0\n");

    for (const badVerRaw of ["1.51\n1.43\n", "1.51-corrupt\n", "1. 51\n"]) {
      writeFileSync(join(stateDir, "local_version_raw_override"), "1\n");
      writeFileSync(join(stateDir, "local_version_raw_msg"), badVerRaw);
      writeFileSync(join(stateDir, "log.txt"), "");
      const malformedVersionProbe = await spawnAsync(
        "bash",
        ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
        { cwd: root, env, encoding: "utf8" },
      );
      assert.equal(malformedVersionProbe.status, 1, `malformed docker version '${badVerRaw.trim()}' must not grant platform capabilities`);
      assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save"), false);
    }
    writeFileSync(join(stateDir, "local_version_raw_override"), "0\n");

    // Conflicting multiline 'docker info' output (valid overlay2 first line followed by containerd second line) on API 1.47
    // must keep LOCAL_STORE_KIND='unknown' and never authorize unqualified docker save!
    writeFileSync(join(stateDir, "daemon_api_version"), "1.47\n");
    writeFileSync(
      join(stateDir, "local_driver_info"),
      'overlay2|[["Backing Filesystem","extfs"]]\noverlayfs|[["driver-type","io.containerd.snapshotter.v1"]]\n',
    );
    writeFileSync(join(stateDir, "log.txt"), "");
    const multilineDriverInfo = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(multilineDriverInfo.status, 1, "conflicting multiline docker info must not classify as classic store");
    assert.match(multilineDriverInfo.stderr, /refusing unverifiable unknown-store image/);
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save"), false);

    // Unqualified inspect (API 1.48 containerd store) returning unknown/garbage descriptor media type
    // must fail closed without planning or running docker pull or docker save!
    writeFileSync(join(stateDir, "daemon_api_version"), "1.48\n");
    writeFileSync(join(stateDir, "inspect_supports_platform"), "1\n");
    writeFileSync(join(stateDir, "save_supports_platform"), "1\n");
    writeFileSync(join(stateDir, "local_driver_info"), 'overlayfs|[["driver-type","io.containerd.snapshotter.v1"]]\n');
    writeFileSync(join(stateDir, "local_default_arch"), "arm64\n");
    writeFileSync(join(stateDir, "local_default_layers"), `${staleLayer}\n`);
    writeFileSync(join(stateDir, "local_mediatype"), "garbage\n");
    writeFileSync(join(stateDir, "log.txt"), "");
    const garbageDescriptorDry = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "--dry-run", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(garbageDescriptorDry.status, 1, "unknown descriptor media type on API 1.48 must fail in dry-run");
    assert.match(garbageDescriptorDry.stderr, /unrecognized descriptor media type/);
    assert.equal(garbageDescriptorDry.stdout.includes("planned pull"), false);

    const garbageDescriptorLive = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(garbageDescriptorLive.status, 1, "unknown descriptor media type on API 1.48 must fail before docker pull");
    assert.match(garbageDescriptorLive.stderr, /unrecognized descriptor media type/);
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker pull"), false);
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save"), false);
  } finally {
    cleanup();
  }
});

test("stream-images-ssh.sh: trailing blank records fail closed across all probes", async () => {
  const { stateDir, env, layerA, layerB, staleLayer, cleanup } = createStreamSshFixture({ localAmd64Present: "1" });
  try {
    // Trailing blank records (\n\n) must NOT be silently stripped by Bash command substitution across
    // remote arch probe, docker version, docker info, local inspect, missing-image stderr, and post-load inspect!
    writeFileSync(join(stateDir, "daemon_api_version"), "1.51\n");
    writeFileSync(join(stateDir, "local_mediatype"), "application/vnd.oci.image.manifest.v1+json\n");
    writeFileSync(join(stateDir, "local_amd64_present"), "1\n");
    writeFileSync(join(stateDir, "local_amd64_layers"), `${layerA},${layerB}\n`);

    // (a) Remote architecture probe with trailing blank record ("x86_64\n\n") -> exit 1
    writeFileSync(join(stateDir, "remote_arch"), "x86_64\n\n");
    const trailingBlankRemoteArch = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(trailingBlankRemoteArch.status, 1, "trailing blank record in remote arch probe must fail closed");
    writeFileSync(join(stateDir, "remote_arch"), "x86_64\n");

    // (b) Local docker version with trailing blank record ("1.51\n\n") on containerd store -> SERVER_API_VER="" -> exit 1
    writeFileSync(join(stateDir, "local_version_raw_override"), "1\n");
    writeFileSync(join(stateDir, "local_version_raw_msg"), "1.51\n\n");
    writeFileSync(join(stateDir, "log.txt"), "");
    const trailingBlankVersion = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(trailingBlankVersion.status, 1, "trailing blank record in docker version must not grant platform capabilities");
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save"), false);
    writeFileSync(join(stateDir, "local_version_raw_override"), "0\n");

    // (c) Local docker info with trailing blank record on API 1.47 -> LOCAL_STORE_KIND="unknown" -> exit 1
    writeFileSync(join(stateDir, "daemon_api_version"), "1.47\n");
    writeFileSync(join(stateDir, "local_driver_info"), 'overlay2|[["Backing Filesystem","extfs"]]\n\n');
    writeFileSync(join(stateDir, "log.txt"), "");
    const trailingBlankDriverInfo = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(trailingBlankDriverInfo.status, 1, "trailing blank record in docker info must not classify as classic store");
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker save"), false);
    writeFileSync(join(stateDir, "daemon_api_version"), "1.51\n");
    writeFileSync(join(stateDir, "local_driver_info"), 'overlayfs|[["driver-type","io.containerd.snapshotter.v1"]]\n');

    // (d) Local inspect stdout with trailing blank record -> exit 1, zero pull!
    writeFileSync(join(stateDir, "local_inspect_force_ok_raw"), "1\n");
    writeFileSync(join(stateDir, "local_inspect_ok_raw_msg"), `arm64|${staleLayer}|application/vnd.oci.image.manifest.v1+json\n\n`);
    writeFileSync(join(stateDir, "log.txt"), "");
    const trailingBlankLocalInspect = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(trailingBlankLocalInspect.status, 1, "trailing blank record in local inspect stdout must fail closed");
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker pull"), false);
    writeFileSync(join(stateDir, "local_inspect_force_ok_raw"), "0\n");

    // (e) Missing-image stderr with trailing blank record -> exit 1, zero pull!
    writeFileSync(join(stateDir, "local_inspect_force_err"), "1\n");
    writeFileSync(join(stateDir, "local_inspect_err_msg"), "Error response from daemon: No such image: opengent/gateway:v0.1.16\n\n");
    writeFileSync(join(stateDir, "log.txt"), "");
    const trailingBlankMissingErr = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "--pull-missing", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(trailingBlankMissingErr.status, 1, "trailing blank record in inspect missing-image stderr must fail closed");
    assert.equal(readFileSync(join(stateDir, "log.txt"), "utf8").includes("docker pull"), false);
    writeFileSync(join(stateDir, "local_inspect_force_err"), "0\n");

    // (f) Post-load remote inspect stdout with trailing blank record -> exit 1!
    writeFileSync(join(stateDir, "remote_inspect_raw_override"), "1\n");
    writeFileSync(join(stateDir, "remote_inspect_raw_msg"), `amd64|${layerA},${layerB}\n\n`);
    const trailingBlankPostInspect = await spawnAsync(
      "bash",
      ["scripts/stream-images-ssh.sh", "--host", "ops@stream-host.example.invalid", "opengent/gateway:v0.1.16"],
      { cwd: root, env, encoding: "utf8" },
    );
    assert.equal(trailingBlankPostInspect.status, 1, "trailing blank record in remote post-load inspect must fail closed");
    assert.match(trailingBlankPostInspect.stderr, /malformed multi-line or whitespace-containing inspect output/);
    writeFileSync(join(stateDir, "remote_inspect_raw_override"), "0\n");
  } finally {
    cleanup();
  }
});

test("awaitAllSettledOrThrow waits for all sibling tasks before finally cleanup on immediate rejection", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-settled-cleanup-"));
  const sentinel = join(work, "fixture.txt");
  writeFileSync(sentinel, "alive\n");

  let siblingSawFixture = false;
  let caughtErr = null;
  try {
    await awaitAllSettledOrThrow([
      (async () => {
        throw new Error("immediate-branch-failure");
      })(),
      (async () => {
        await new Promise((r) => setTimeout(r, 120));
        siblingSawFixture = existsSync(sentinel) && readFileSync(sentinel, "utf8") === "alive\n";
      })(),
    ]);
  } catch (err) {
    caughtErr = err;
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
  assert.equal(siblingSawFixture, true, "sibling branch must finish reading fixture before finally cleanup runs");
  assert.match(String(caughtErr?.message), /immediate-branch-failure/);

  await assert.rejects(
    () =>
      awaitAllSettledOrThrow([
        Promise.reject(new Error("err-1")),
        Promise.reject(new Error("err-2")),
      ]),
    (err) => err instanceof AggregateError && err.errors.length === 2,
  );
});

test("detect-publish-targets.sh lazy Go graph, Unicode header lexer, fail-closed fallback, and shared-package import alias matrix", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-detect-lazy-"));
  try {
    const runReal = async (label, files) => {
      const f = join(work, `${label}.txt`);
      writeFileSync(f, `${files.join("\n")}\n`);
      const stdout = await execFileAsync("bash", ["scripts/detect-publish-targets.sh", "--files-file", f, "--format", "json"], {
        cwd: root,
        env: cleanBaseEnv,
        encoding: "utf8",
      });
      return JSON.parse(stdout);
    };

    const [docsRes, adminRes, svcRes, cfgRes, domRes, apiRes] = await awaitAllSettledOrThrow([
      runReal("docs", ["docs/README.md"]),
      runReal("admin", ["admin-web/src/main.tsx"]),
      runReal("svc", ["server/internal/service/egress_request.go"]),
      runReal("cfg", ["server/internal/config/config.go"]),
      runReal("dom", ["server/internal/domain/instance.go"]),
      runReal("api", ["server/api/openapi.yaml"]),
    ]);

    assert.deepEqual(docsRes.platform_targets, []);
    assert.equal(docsRes.has_any_image, false);
    assert.deepEqual(adminRes.platform_targets, ["gateway"]);
    assert.equal(adminRes.need_runtime, false);
    assert.ok(svcRes.platform_targets.includes("server"));
    assert.equal(svcRes.need_runtime, false);
    assert.ok(cfgRes.platform_targets.includes("server"));
    assert.ok(domRes.platform_targets.includes("server"));
    assert.equal(domRes.need_runtime, true);
    assert.deepEqual(apiRes.platform_targets, ["server"]);
    assert.equal(apiRes.need_api_compat, true);

    // 1) Synthetic repo covering Unicode Go package names (package 中文, package a中type),
    // UTF-8 BOM, multiline block comments, multiple import blocks, raw backtick imports,
    // build tags (//go:build ignore vs linux), fake imports inside bodies, AND precision
    // shared-package (internal/domain) import forms: single-line default, single-line alias,
    // grouped raw-string alias, grouped double-quoted alias, and blank import.
    const synth = join(work, "synth");
    for (const rel of [
      "scripts",
      "server/cmd/server",
      "server/cmd/gateway",
      "server/cmd/og-init",
      "server/cmd/relay",
      "server/cmd/operator",
      "server/internal/alpha",
      "server/internal/beta",
      "server/internal/gamma",
      "server/internal/delta",
      "server/internal/ignored",
      "server/internal/unused",
      "server/internal/uni1",
      "server/internal/uni2",
      "server/internal/domain",
    ]) {
      mkdirSync(join(synth, rel), { recursive: true });
    }
    writeFileSync(join(synth, "scripts/detect-publish-targets.sh"), readFileSync(join(root, "scripts/detect-publish-targets.sh")), {
      mode: 0o755,
    });

    // cmd/server: BOM + multiline comment + multiple import blocks + raw string + single-line default domain import + fake import in const
    writeFileSync(
      join(synth, "server/cmd/server/main.go"),
      "\ufeff" +
        [
          "//go:build linux",
          "",
          "/* package fake",
          'import "github.com/opengent7/opengent/server/internal/unused" */',
          "package main",
          'import _ "github.com/opengent7/opengent/server/internal/alpha"',
          'import "github.com/opengent7/opengent/server/internal/domain"',
          "import (",
          "  b `github.com/opengent7/opengent/server/internal/beta`",
          '  _ "github.com/opengent7/opengent/server/internal/uni1"',
          ")",
          'const fake = `import "github.com/opengent7/opengent/server/internal/unused"`',
          "func main() { _ = b.V; _ = domain.ServerSym }",
        ].join("\n") +
        "\n",
    );
    // //go:build ignore file must be skipped
    writeFileSync(
      join(synth, "server/cmd/server/ignored.go"),
      [
        "//go:build ignore",
        "",
        "package main",
        'import _ "github.com/opengent7/opengent/server/internal/ignored"',
      ].join("\n") + "\n",
    );
    // Unicode package names: `package 中文` and `package a中type` (identifier ending with Go keyword "type")
    writeFileSync(
      join(synth, "server/internal/uni1/u1.go"),
      [
        "package 中文",
        'import "github.com/opengent7/opengent/server/internal/gamma"',
        'import _ "github.com/opengent7/opengent/server/internal/uni2"',
        "var X = gamma.V",
      ].join("\n") + "\n",
    );
    writeFileSync(
      join(synth, "server/internal/uni2/u2.go"),
      [
        "package a中type",
        'import "github.com/opengent7/opengent/server/internal/delta"',
        "var Y = delta.V",
      ].join("\n") + "\n",
    );

    // cmd/gateway: single-line explicit alias for internal/domain
    writeFileSync(
      join(synth, "server/cmd/gateway/main.go"),
      [
        "package main",
        'import gw "github.com/opengent7/opengent/server/internal/domain"',
        "func main() { _ = gw.GatewaySym }",
      ].join("\n") + "\n",
    );
    // cmd/og-init (runtime): grouped raw-string alias for internal/domain
    writeFileSync(
      join(synth, "server/cmd/og-init/main.go"),
      [
        "package main",
        "import (",
        "  rt `github.com/opengent7/opengent/server/internal/domain`",
        ")",
        "func main() { _ = rt.RuntimeSym }",
      ].join("\n") + "\n",
    );
    // cmd/relay: grouped double-quoted alias for internal/domain
    writeFileSync(
      join(synth, "server/cmd/relay/main.go"),
      [
        "package main",
        "import (",
        '  rl "github.com/opengent7/opengent/server/internal/domain"',
        ")",
        "func main() { _ = rl.RelaySym }",
      ].join("\n") + "\n",
    );
    // cmd/operator: blank import only -> does not hit pure symbol files
    writeFileSync(
      join(synth, "server/cmd/operator/main.go"),
      [
        "package main",
        'import _ "github.com/opengent7/opengent/server/internal/domain"',
        "func main() {}",
      ].join("\n") + "\n",
    );

    writeFileSync(join(synth, "server/internal/alpha/a.go"), "package alpha\nconst V = 1\n");
    writeFileSync(join(synth, "server/internal/beta/b.go"), "package beta\nconst V = 1\n");
    writeFileSync(join(synth, "server/internal/gamma/g.go"), "package gamma\nconst V = 1\n");
    writeFileSync(join(synth, "server/internal/delta/d.go"), "package delta\nconst V = 1\n");
    writeFileSync(join(synth, "server/internal/ignored/i.go"), "package ignored\nconst V = 1\n");
    writeFileSync(join(synth, "server/internal/unused/u.go"), "package unused\nconst V = 1\n");

    writeFileSync(join(synth, "server/internal/domain/server_sym.go"), "package domain\nconst ServerSym = 1\n");
    writeFileSync(join(synth, "server/internal/domain/gateway_sym.go"), "package domain\nconst GatewaySym = 2\n");
    writeFileSync(join(synth, "server/internal/domain/runtime_sym.go"), "package domain\nconst RuntimeSym = 3\n");
    writeFileSync(join(synth, "server/internal/domain/relay_sym.go"), "package domain\nconst RelaySym = 4\n");
    writeFileSync(join(synth, "server/internal/domain/other_sym.go"), "package domain\nconst OtherSym = 5\n");

    // 1b) Separate fail-closed shared-package fixture verifying dot import (`import . "..."`)
    //     and unprovable symbol reference (`s.UnknownExternalSym`) conservatively hit ALL domain files
    //     without spilling into unrelated precise importers.
    const synthFallback = join(work, "synth-fallback");
    for (const rel of [
      "scripts",
      "server/cmd/server",
      "server/cmd/gateway",
      "server/cmd/og-init",
      "server/cmd/relay",
      "server/internal/domain",
    ]) {
      mkdirSync(join(synthFallback, rel), { recursive: true });
    }
    writeFileSync(
      join(synthFallback, "scripts/detect-publish-targets.sh"),
      readFileSync(join(root, "scripts/detect-publish-targets.sh")),
      { mode: 0o755 },
    );
    writeFileSync(
      join(synthFallback, "server/cmd/relay/main.go"),
      [
        "package main",
        'import . "github.com/opengent7/opengent/server/internal/domain"',
        "func main() { _ = GatewaySym }",
      ].join("\n") + "\n",
    );
    writeFileSync(
      join(synthFallback, "server/cmd/server/main.go"),
      [
        "package main",
        'import s "github.com/opengent7/opengent/server/internal/domain"',
        "func main() { _ = s.UnknownExternalSym }",
      ].join("\n") + "\n",
    );
    writeFileSync(
      join(synthFallback, "server/cmd/gateway/main.go"),
      [
        "package main",
        'import gw "github.com/opengent7/opengent/server/internal/domain"',
        "func main() { _ = gw.GatewaySym }",
      ].join("\n") + "\n",
    );
    writeFileSync(
      join(synthFallback, "server/cmd/og-init/main.go"),
      [
        "package main",
        "import (",
        "  rt `github.com/opengent7/opengent/server/internal/domain`",
        ")",
        "func main() { _ = rt.RuntimeSym }",
      ].join("\n") + "\n",
    );
    writeFileSync(join(synthFallback, "server/internal/domain/gateway_sym.go"), "package domain\nconst GatewaySym = 1\n");
    writeFileSync(join(synthFallback, "server/internal/domain/runtime_sym.go"), "package domain\nconst RuntimeSym = 2\n");
    writeFileSync(join(synthFallback, "server/internal/domain/other_sym.go"), "package domain\nconst OtherSym = 3\n");

    const runSynth = async (dir, label, files) => {
      const f = join(work, `synth-${label}.txt`);
      writeFileSync(f, `${files.join("\n")}\n`);
      const stdout = await execFileAsync("bash", ["scripts/detect-publish-targets.sh", "--files-file", f, "--format", "json"], {
        cwd: dir,
        env: cleanBaseEnv,
        encoding: "utf8",
      });
      return JSON.parse(stdout);
    };

    const [
      alphaR,
      betaR,
      gammaR,
      deltaR,
      ignoredR,
      unusedR,
      domServerR,
      domGatewayR,
      domRuntimeR,
      domRelayR,
      domOtherR,
      domFallbackOtherR,
    ] = await awaitAllSettledOrThrow([
      runSynth(synth, "alpha", ["server/internal/alpha/a.go"]),
      runSynth(synth, "beta", ["server/internal/beta/b.go"]),
      runSynth(synth, "gamma", ["server/internal/gamma/g.go"]),
      runSynth(synth, "delta", ["server/internal/delta/d.go"]),
      runSynth(synth, "ignored", ["server/internal/ignored/i.go"]),
      runSynth(synth, "unused", ["server/internal/unused/u.go"]),
      runSynth(synth, "dom-server", ["server/internal/domain/server_sym.go"]),
      runSynth(synth, "dom-gateway", ["server/internal/domain/gateway_sym.go"]),
      runSynth(synth, "dom-runtime", ["server/internal/domain/runtime_sym.go"]),
      runSynth(synth, "dom-relay", ["server/internal/domain/relay_sym.go"]),
      runSynth(synth, "dom-other", ["server/internal/domain/other_sym.go"]),
      runSynth(synthFallback, "dom-fallback-other", ["server/internal/domain/other_sym.go"]),
    ]);

    assert.deepEqual(alphaR.platform_targets, ["server"]);
    assert.deepEqual(betaR.platform_targets, ["server"]);
    assert.deepEqual(gammaR.platform_targets, ["server"], "package 中文 must not drop its first import");
    assert.deepEqual(deltaR.platform_targets, ["server"], "package a中type must not drop its first import");
    assert.deepEqual(ignoredR.platform_targets, [], "//go:build ignore file must be excluded");
    assert.deepEqual(unusedR.platform_targets, []);

    // Precision shared-package domain symbol matrix assertions across all 4 import forms + blank import:
    assert.deepEqual(domServerR.platform_targets, ["server"], "single-line default import must isolate server");
    assert.equal(domServerR.need_runtime, false);

    assert.deepEqual(domGatewayR.platform_targets, ["gateway"], "single-line alias import must isolate gateway");
    assert.equal(domGatewayR.need_runtime, false);

    assert.deepEqual(domRuntimeR.platform_targets, []);
    assert.equal(domRuntimeR.need_runtime, true, "grouped raw-string alias in cmd/og-init must trigger runtime");

    assert.deepEqual(domRelayR.platform_targets, ["relay"], "grouped double-quoted alias must isolate relay");
    assert.equal(domRelayR.need_runtime, false);

    assert.deepEqual(domOtherR.platform_targets, [], "blank import and unrelated symbols must not trigger targets");
    assert.equal(domOtherR.need_runtime, false);

    // Fail-closed dot import (relay) + unprovable symbol (server) both trigger on other_sym.go without hitting gateway/runtime:
    assert.deepEqual(domFallbackOtherR.platform_targets, ["server", "relay"]);
    assert.equal(domFallbackOtherR.need_runtime, false);

    // 1c) Variadic & slice selector matrix: `...domain.T` (default), `...d.T` (aliased), `... d.T`, `[]d.T`,
    //     while verifying chained field selector `x.d.T` does NOT falsely match package alias `d`.
    const synthVar = join(work, "synth-variadic");
    for (const rel of [
      "scripts",
      "server/cmd/server",
      "server/cmd/gateway",
      "server/cmd/relay",
      "server/cmd/og-init",
      "server/internal/domain",
    ]) {
      mkdirSync(join(synthVar, rel), { recursive: true });
    }
    writeFileSync(
      join(synthVar, "scripts/detect-publish-targets.sh"),
      readFileSync(join(root, "scripts/detect-publish-targets.sh")),
      { mode: 0o755 },
    );
    writeFileSync(
      join(synthVar, "server/cmd/server/main.go"),
      [
        "package main",
        'import "github.com/opengent7/opengent/server/internal/domain"',
        "func useDefaultVariadic(v ...domain.DefaultVarT) {}",
        "func main() { useDefaultVariadic() }",
      ].join("\n") + "\n",
    );
    writeFileSync(
      join(synthVar, "server/cmd/gateway/main.go"),
      [
        "package main",
        'import d "github.com/opengent7/opengent/server/internal/domain"',
        "type box struct { d struct { ChainedOnly int } }",
        "func useAliasedVariadic(v ...d.AliasVarT) {}",
        "func useSpacedVariadic(v ... d.SpacedVarT) {}",
        "func useSlice(v []d.SliceT) {}",
        "func main() { var x box; _ = x.d.ChainedOnly; useAliasedVariadic(); useSpacedVariadic(); useSlice(nil) }",
      ].join("\n") + "\n",
    );
    writeFileSync(
      join(synthVar, "server/cmd/relay/main.go"),
      [
        "package main",
        'import d "github.com/opengent7/opengent/server/internal/domain"',
        "type holder struct { d struct { ChainedOnly int } }",
        "func main() { var x holder; _ = x.d.ChainedOnly; _ = d.RelayOnlyT{} }",
      ].join("\n") + "\n",
    );
    writeFileSync(
      join(synthVar, "server/cmd/og-init/main.go"),
      [
        "package main",
        'import d "github.com/opengent7/opengent/server/internal/domain"',
        "func useRt(v ...d.RuntimeVarT) { _ = d.IotaThird; _ = d.MultiConstB }",
        "func main() { useRt() }",
      ].join("\n") + "\n",
    );
    writeFileSync(join(synthVar, "server/internal/domain/default_var.go"), "package domain\ntype DefaultVarT struct{}\n");
    writeFileSync(join(synthVar, "server/internal/domain/alias_var.go"), "package domain\ntype AliasVarT struct{}\n");
    writeFileSync(join(synthVar, "server/internal/domain/spaced_var.go"), "package domain\ntype SpacedVarT struct{}\n");
    writeFileSync(join(synthVar, "server/internal/domain/slice_t.go"), "package domain\ntype SliceT struct{}\n");
    writeFileSync(join(synthVar, "server/internal/domain/relay_only.go"), "package domain\ntype RelayOnlyT struct{}\n");
    writeFileSync(
      join(synthVar, "server/internal/domain/runtime_var.go"),
      [
        "package domain",
        "type RuntimeVarT struct{}",
        "type IotaEnum int",
        "const (",
        "  IotaFirst IotaEnum = iota",
        "  IotaSecond",
        "  IotaThird",
        "  IotaFourth",
        ")",
        "const MultiConstA, MultiConstB = 1, 2",
      ].join("\n") + "\n",
    );
    writeFileSync(join(synthVar, "server/internal/domain/chained_only.go"), "package domain\ntype ChainedOnly struct{}\n");

    const [varDefaultR, varAliasR, varSpacedR, varSliceR, varRuntimeR, varChainedR] = await awaitAllSettledOrThrow([
      runSynth(synthVar, "var-default", ["server/internal/domain/default_var.go"]),
      runSynth(synthVar, "var-alias", ["server/internal/domain/alias_var.go"]),
      runSynth(synthVar, "var-spaced", ["server/internal/domain/spaced_var.go"]),
      runSynth(synthVar, "var-slice", ["server/internal/domain/slice_t.go"]),
      runSynth(synthVar, "var-runtime", ["server/internal/domain/runtime_var.go"]),
      runSynth(synthVar, "var-chained", ["server/internal/domain/chained_only.go"]),
    ]);
    assert.deepEqual(varDefaultR.platform_targets, ["server"], "variadic ...domain.T must match default import");
    assert.equal(varDefaultR.need_runtime, false);
    assert.deepEqual(varAliasR.platform_targets, ["gateway"], "variadic ...d.T must match aliased import");
    assert.equal(varAliasR.need_runtime, false);
    assert.deepEqual(varSpacedR.platform_targets, ["gateway"], "variadic ... d.T must match aliased import");
    assert.equal(varSpacedR.need_runtime, false);
    assert.deepEqual(varSliceR.platform_targets, ["gateway"], "slice []d.T must match aliased import");
    assert.equal(varSliceR.need_runtime, false);
    assert.deepEqual(varRuntimeR.platform_targets, []);
    assert.equal(varRuntimeR.need_runtime, true, "variadic ...d.T in cmd/og-init must trigger runtime");
    assert.deepEqual(varChainedR.platform_targets, [], "chained selector x.d.ChainedOnly must NOT match package alias d");
    assert.equal(varChainedR.need_runtime, false);

    // 1d) Token-stream declaration matrix for multiline/nested Go const/var/type/func declarations
    //     using transitive intra-package deps (each target file also defines `const Other = 0` so
    //     empty-defs fallback can NEVER mask a missed declaration).
    const synthDecls = join(work, "synth-decls");
    for (const rel of [
      "scripts",
      "server/cmd/server",
      "server/cmd/og-init",
      "server/internal/domain",
    ]) {
      mkdirSync(join(synthDecls, rel), { recursive: true });
    }
    writeFileSync(
      join(synthDecls, "scripts/detect-publish-targets.sh"),
      readFileSync(join(root, "scripts/detect-publish-targets.sh")),
      { mode: 0o755 },
    );
    writeFileSync(
      join(synthDecls, "server/cmd/server/main.go"),
      [
        "package main",
        'import "github.com/opengent7/opengent/server/internal/domain"',
        "func main() { _ = domain.ServerOnly }",
      ].join("\n") + "\n",
    );
    writeFileSync(
      join(synthDecls, "server/cmd/og-init/main.go"),
      [
        "package main",
        'import "github.com/opengent7/opengent/server/internal/domain"',
        "func main() {",
        "  _ = domain.UsedMultilineConst",
        "  _ = domain.UsedCommentVar",
        "  _ = domain.UsedNestedParenVar",
        "  _ = domain.UsedIotaAndChan",
        "  _ = domain.UsedGenericBox[int]{}",
        "}",
      ].join("\n") + "\n",
    );
    writeFileSync(
      join(synthDecls, "server/internal/domain/server_only.go"),
      "package domain\nconst ServerOnly = 1\n",
    );
    writeFileSync(
      join(synthDecls, "server/internal/domain/bridge.go"),
      [
        "package domain",
        "var UsedMultilineConst = MultiLineA",
        "var UsedCommentVar = AfterCommentVar",
        "var UsedNestedParenVar = AfterNestedParenB",
        "var UsedIotaAndChan = int(IotaThree) + len(RecvChan)",
        "type UsedGenericBox[T any] struct{ V GenericItem[T] }",
      ].join("\n") + "\n",
    );
    // (1) Multiline const spec with comment after comma: `const (\n A, // comment\n B = 1, 2\n)`
    writeFileSync(
      join(synthDecls, "server/internal/domain/multiline_const.go"),
      [
        "package domain",
        "const OtherMultiline = 0",
        "const (",
        "  MultiLineA, // comment",
        "  MultiLineB = 1, 2",
        ")",
      ].join("\n") + "\n",
    );
    // (2) Single var with inline comment + newline before ident: `var // comment\nAfterCommentVar = 1`
    writeFileSync(
      join(synthDecls, "server/internal/domain/comment_var.go"),
      [
        "package domain",
        "const OtherCommentVar = 0",
        "var // comment",
        "AfterCommentVar = 1",
      ].join("\n") + "\n",
    );
    // (3) Grouped var block with nested multi-line `append(...)` whose `)` must NOT terminate the group
    writeFileSync(
      join(synthDecls, "server/internal/domain/nested_paren_var.go"),
      [
        "package domain",
        "const OtherNestedParen = 0",
        "var (",
        "  NestedParenA = append([]int{},",
        "    1,",
        "  )",
        "  AfterNestedParenB = 2",
        ")",
      ].join("\n") + "\n",
    );
    // (4) Continuous iota block + receive-only channel + multi-ident single line
    writeFileSync(
      join(synthDecls, "server/internal/domain/iota_chan.go"),
      [
        "package domain",
        "const OtherIota = 0",
        "type Step int",
        "const (",
        "  IotaOne Step = iota",
        "  IotaTwo",
        "  IotaThree",
        "  IotaFour",
        ")",
        "var RecvChan <-chan int",
      ].join("\n") + "\n",
    );
    // (5) Generic type + generic receiver method
    writeFileSync(
      join(synthDecls, "server/internal/domain/generic_type.go"),
      [
        "package domain",
        "const OtherGeneric = 0",
        "type (",
        "  GenericItem[T any] struct {",
        "    Val T",
        "  }",
        ")",
        "func (g *GenericItem[T]) Get() T { return g.Val }",
      ].join("\n") + "\n",
    );
    // (6) Unreferenced control file with non-empty defs: must NOT trigger runtime or server
    writeFileSync(
      join(synthDecls, "server/internal/domain/unused_decl.go"),
      "package domain\nconst UnusedDecl = 99\n",
    );

    const [declMultiR, declCommentR, declNestedR, declIotaR, declGenericR, declUnusedR] = await awaitAllSettledOrThrow([
      runSynth(synthDecls, "decl-multiline-const", ["server/internal/domain/multiline_const.go"]),
      runSynth(synthDecls, "decl-comment-var", ["server/internal/domain/comment_var.go"]),
      runSynth(synthDecls, "decl-nested-paren", ["server/internal/domain/nested_paren_var.go"]),
      runSynth(synthDecls, "decl-iota-chan", ["server/internal/domain/iota_chan.go"]),
      runSynth(synthDecls, "decl-generic", ["server/internal/domain/generic_type.go"]),
      runSynth(synthDecls, "decl-unused", ["server/internal/domain/unused_decl.go"]),
    ]);
    assert.deepEqual(declMultiR.platform_targets, []);
    assert.equal(declMultiR.need_runtime, true, "multiline const A, // comment\\n B = 1, 2 must transitively trigger runtime");
    assert.deepEqual(declCommentR.platform_targets, []);
    assert.equal(declCommentR.need_runtime, true, "var // comment\\n A = 1 must transitively trigger runtime");
    assert.deepEqual(declNestedR.platform_targets, []);
    assert.equal(declNestedR.need_runtime, true, "grouped var with nested append(...) must not stop before B");
    assert.deepEqual(declIotaR.platform_targets, []);
    assert.equal(declIotaR.need_runtime, true, "iota block + <-chan var must transitively trigger runtime");
    assert.deepEqual(declGenericR.platform_targets, []);
    assert.equal(declGenericR.need_runtime, true, "grouped generic type + generic receiver must transitively trigger runtime");
    assert.deepEqual(declUnusedR.platform_targets, []);
    assert.equal(declUnusedR.need_runtime, false, "unreferenced domain file must stay isolated (no false fallback_all)");

    // 1e) Hex/numeric literal boundary matrix (`0xFE+Helper`, `0x1e-Helper`, `0x1p+2`, `1e+2`, `0x1p+Helper` negative)
    //     AND side-effecting package-level var initializers (`var (Unused = register())`, `var Unused2 = register()`, `var _ = register()`).
    const synthHexInit = join(work, "synth-hex-init");
    for (const rel of [
      "scripts",
      "server/cmd/server",
      "server/cmd/og-init",
      "server/internal/domain",
    ]) {
      mkdirSync(join(synthHexInit, rel), { recursive: true });
    }
    writeFileSync(
      join(synthHexInit, "scripts/detect-publish-targets.sh"),
      readFileSync(join(root, "scripts/detect-publish-targets.sh")),
      { mode: 0o755 },
    );
    writeFileSync(
      join(synthHexInit, "server/cmd/server/main.go"),
      [
        "package main",
        'import "github.com/opengent7/opengent/server/internal/domain"',
        "func main() { _ = domain.ServerOnly }",
      ].join("\n") + "\n",
    );
    writeFileSync(
      join(synthHexInit, "server/cmd/og-init/main.go"),
      [
        "package main",
        'import "github.com/opengent7/opengent/server/internal/domain"',
        "func main() { _ = domain.UsedHexPlus; _ = domain.UsedHexMinus; _ = domain.UsedExpNums }",
      ].join("\n") + "\n",
    );
    writeFileSync(join(synthHexInit, "server/internal/domain/server_only.go"), "package domain\nconst ServerOnly = 1\n");
    writeFileSync(
      join(synthHexInit, "server/internal/domain/hex_users.go"),
      [
        "package domain",
        "const UsedHexPlus = 0xFE+HelperHexPlus",
        "const UsedHexMinus = 0x1e-HelperHexMinus",
        "const UsedExpNums = 0x1p+2 + 1e+2",
      ].join("\n") + "\n",
    );
    writeFileSync(
      join(synthHexInit, "server/internal/domain/helper_hex_plus.go"),
      "package domain\nconst OtherHexPlus = 0\nconst HelperHexPlus = 1\n",
    );
    writeFileSync(
      join(synthHexInit, "server/internal/domain/helper_hex_minus.go"),
      "package domain\nconst OtherHexMinus = 0\nconst HelperHexMinus = 1\n",
    );
    // Pure stdlib errors.New on an unreferenced file must NOT trigger runtime (keeps alert.go-style isolation).
    writeFileSync(
      join(synthHexInit, "server/internal/domain/pure_err.go"),
      'package domain\nimport "errors"\nvar ErrPureUnused = errors.New("pure")\n',
    );
    // Side-effecting var initializers: grouped `var (Unused = registerGroup())`, single `var Unused2 = registerSingle()`, blank `var _ = registerBlank()`
    writeFileSync(
      join(synthHexInit, "server/internal/domain/var_init_group.go"),
      "package domain\nconst OtherGroup = 0\nvar (\n  UnusedGroup = registerGroup()\n)\n",
    );
    writeFileSync(
      join(synthHexInit, "server/internal/domain/var_init_single.go"),
      "package domain\nconst OtherSingle = 0\nvar UnusedSingle = registerSingle()\n",
    );
    writeFileSync(
      join(synthHexInit, "server/internal/domain/var_init_blank.go"),
      "package domain\nconst OtherBlank = 0\nvar _ = registerBlank()\n",
    );
    writeFileSync(
      join(synthHexInit, "server/internal/domain/leaf_group.go"),
      "package domain\nconst OtherLeafGroup = 0\nfunc registerGroup() int { return 1 }\n",
    );
    writeFileSync(
      join(synthHexInit, "server/internal/domain/leaf_single.go"),
      "package domain\nconst OtherLeafSingle = 0\nfunc registerSingle() int { return 1 }\n",
    );
    writeFileSync(
      join(synthHexInit, "server/internal/domain/leaf_blank.go"),
      "package domain\nconst OtherLeafBlank = 0\nfunc registerBlank() int { return 1 }\n",
    );

    const [hexPlusR, hexMinusR, pureErrR, leafGroupR, leafSingleR, leafBlankR] = await awaitAllSettledOrThrow([
      runSynth(synthHexInit, "hex-plus", ["server/internal/domain/helper_hex_plus.go"]),
      runSynth(synthHexInit, "hex-minus", ["server/internal/domain/helper_hex_minus.go"]),
      runSynth(synthHexInit, "pure-err", ["server/internal/domain/pure_err.go"]),
      runSynth(synthHexInit, "leaf-group", ["server/internal/domain/leaf_group.go"]),
      runSynth(synthHexInit, "leaf-single", ["server/internal/domain/leaf_single.go"]),
      runSynth(synthHexInit, "leaf-blank", ["server/internal/domain/leaf_blank.go"]),
    ]);
    assert.deepEqual(hexPlusR.platform_targets, []);
    assert.equal(hexPlusR.need_runtime, true, "0xFE+HelperHexPlus must NOT swallow +HelperHexPlus");
    assert.deepEqual(hexMinusR.platform_targets, []);
    assert.equal(hexMinusR.need_runtime, true, "0x1e-HelperHexMinus must NOT swallow -HelperHexMinus");
    assert.deepEqual(pureErrR.platform_targets, []);
    assert.equal(pureErrR.need_runtime, false, "unreferenced pure errors.New var must stay isolated");
    assert.deepEqual(leafGroupR.platform_targets, ["server"]);
    assert.equal(leafGroupR.need_runtime, true, "var (UnusedGroup = registerGroup()) must trigger runtime on leaf_group.go");
    assert.deepEqual(leafSingleR.platform_targets, ["server"]);
    assert.equal(leafSingleR.need_runtime, true, "var UnusedSingle = registerSingle() must trigger runtime on leaf_single.go");
    assert.deepEqual(leafBlankR.platform_targets, ["server"]);
    assert.equal(leafBlankR.need_runtime, true, "var _ = registerBlank() must trigger runtime on leaf_blank.go");

    // 1f) Function TYPE vs function LITERAL matrix inside package-level var initializers:
    //     1. `var Unused = make([]func(), register())` -> impure
    //     2. `var Unused2 = make([]func(int) (string, error), register())` -> impure
    //     3. `var Unused3 = []func(){ makeFn() }` -> impure (composite literal body MUST be scanned)
    //     4. `var Unused4 = func() int { return register() }()` -> IIFE impure
    //     5. `var Unused5 = func() int { return 1 }` -> non-called func literal, NOT impure (isolated!)
    const synthFnCases = [
      {
        name: "make-slice-func",
        initSrc: "package domain\nconst Other = 0\nvar Unused = make([]func(), registerFn())\n",
        leafSrc: "package domain\nconst OtherLeaf = 0\nfunc registerFn() int { return 1 }\n",
        wantRuntime: true,
      },
      {
        name: "make-slice-func-sig",
        initSrc: "package domain\nconst Other = 0\nvar Unused2 = make([]func(int) (string, error), registerFn())\n",
        leafSrc: "package domain\nconst OtherLeaf = 0\nfunc registerFn() int { return 1 }\n",
        wantRuntime: true,
      },
      {
        name: "composite-slice-func",
        initSrc: "package domain\nconst Other = 0\nvar Unused3 = []func(){ makeFn() }\n",
        leafSrc: "package domain\nconst OtherLeaf = 0\nfunc makeFn() func() { return func() {} }\n",
        wantRuntime: true,
      },
      {
        name: "iife-func-literal",
        initSrc: "package domain\nconst Other = 0\nvar Unused4 = func() int { return registerFn() }()\n",
        leafSrc: "package domain\nconst OtherLeaf = 0\nfunc registerFn() int { return 1 }\n",
        wantRuntime: true,
      },
      {
        name: "uncalled-func-literal",
        initSrc: "package domain\nconst Other = 0\nvar Unused5 = func() int { return helperPure() }\n",
        leafSrc: "package domain\nconst OtherLeaf = 0\nfunc helperPure() int { return 1 }\n",
        wantRuntime: false,
      },
    ];
    const fnCaseResults = await awaitAllSettledOrThrow(
      synthFnCases.map(async (tc) => {
        const dir = join(work, `synth-fn-${tc.name}`);
        for (const rel of ["scripts", "server/cmd/og-init", "server/internal/domain"]) {
          mkdirSync(join(dir, rel), { recursive: true });
        }
        writeFileSync(
          join(dir, "scripts/detect-publish-targets.sh"),
          readFileSync(join(root, "scripts/detect-publish-targets.sh")),
          { mode: 0o755 },
        );
        writeFileSync(
          join(dir, "server/cmd/og-init/main.go"),
          'package main\nimport "github.com/opengent7/opengent/server/internal/domain"\nfunc main() { _ = domain.Anchor }\n',
        );
        writeFileSync(join(dir, "server/internal/domain/anchor.go"), "package domain\nconst Anchor = 1\n");
        writeFileSync(join(dir, "server/internal/domain/init_case.go"), tc.initSrc);
        writeFileSync(join(dir, "server/internal/domain/leaf_case.go"), tc.leafSrc);
        const res = await runSynth(dir, `fn-${tc.name}`, ["server/internal/domain/leaf_case.go"]);
        return { tc, res };
      }),
    );
    for (const { tc, res } of fnCaseResults) {
      assert.equal(
        res.need_runtime,
        tc.wantRuntime,
        `func-type/literal case ${tc.name}: expected need_runtime=${tc.wantRuntime}, got ${JSON.stringify(res)}`,
      );
    }

    // 2) Unparseable Go fail-closed fallback:
    //    (a) Unterminated block comment in cmd/server/main.go conservatively treats cmd/server as importing all pkgs.
    //    (b) Unterminated raw string in changed internal/broken/b.go conservatively triggers ALL cmds (including runtime).
    const brokenRepo = join(work, "broken");
    for (const rel of [
      "scripts",
      "server/cmd/server",
      "server/cmd/gateway",
      "server/cmd/og-init",
      "server/internal/broken",
      "server/internal/leaf",
    ]) {
      mkdirSync(join(brokenRepo, rel), { recursive: true });
    }
    writeFileSync(
      join(brokenRepo, "scripts/detect-publish-targets.sh"),
      readFileSync(join(root, "scripts/detect-publish-targets.sh")),
      { mode: 0o755 },
    );
    writeFileSync(join(brokenRepo, "server/cmd/server/main.go"), "/* unterminated comment\npackage main\n");
    writeFileSync(join(brokenRepo, "server/cmd/gateway/main.go"), "package main\nfunc main() {}\n");
    writeFileSync(join(brokenRepo, "server/cmd/og-init/main.go"), "package main\nfunc main() {}\n");
    writeFileSync(join(brokenRepo, "server/internal/leaf/leaf.go"), "package leaf\nconst V = 1\n");
    writeFileSync(join(brokenRepo, "server/internal/broken/b.go"), "package broken\nimport `unterminated\n");

    const [brokenCmdLeafR, brokenPkgChangedR] = await awaitAllSettledOrThrow([
      runSynth(brokenRepo, "broken-cmd-leaf", ["server/internal/leaf/leaf.go"]),
      runSynth(brokenRepo, "broken-pkg-changed", ["server/internal/broken/b.go"]),
    ]);
    assert.deepEqual(
      brokenCmdLeafR.platform_targets,
      ["server"],
      "unparseable cmd/server must conservatively depend on internal/leaf",
    );
    assert.equal(brokenCmdLeafR.need_runtime, false);
    assert.deepEqual(
      brokenPkgChangedR.platform_targets,
      ["server", "gateway", "node", "egress", "operator", "relay"],
      "changing an unparseable internal package must conservatively trigger all canonical platform cmds",
    );
    assert.equal(
      brokenPkgChangedR.need_runtime,
      true,
      "changing an unparseable internal package must conservatively trigger runtime",
    );
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});
});
