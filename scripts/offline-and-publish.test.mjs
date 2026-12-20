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

test("Helm charts remain nil-safe under --reuse-values upgrades from older releases", (t) => {
  try {
    execFileSync("helm", ["version", "--short"], { stdio: "ignore" });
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
  const opReuse = execFileSync(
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
  const opDisabled = execFileSync(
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
  const opPoliciesWithBuilds = execFileSync(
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

  const opPoliciesNoBuilds = execFileSync(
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
    assert.throws(
      () =>
        execFileSync(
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
  const platformReuse = execFileSync(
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
  const platformPrivateOptOut = execFileSync(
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
  const platformNullSections = execFileSync(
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

  const platformPdbDisabled = execFileSync(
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
    assert.throws(
      () =>
        execFileSync("helm", ["template", "opengent", join(root, "deploy/helm/opengent"), flag, value], {
          cwd: root,
          encoding: "utf8",
          stdio: ["ignore", "pipe", "pipe"],
        }),
      pattern,
      `expected ${flag} ${value} to fail validation`,
    );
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

test("t3code-preflight --require-sync-ledger validates D-140 ledger alignment across sync, follow-up, stale, pre-merge, and offline cases", () => {
  const work = mkdtempSync(join(tmpdir(), "og-t3-ledger-"));
  const gitEnv = {
    ...process.env,
    GIT_AUTHOR_NAME: "Test",
    GIT_AUTHOR_EMAIL: "test@example.com",
    GIT_COMMITTER_NAME: "Test",
    GIT_COMMITTER_EMAIL: "test@example.com",
  };
  const git = (cwd, ...args) =>
    execFileSync("git", ["-C", cwd, ...args], { env: gitEnv, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).trim();
  const runPreflight = (repoDir, extraArgs = []) => {
    try {
      const stdout = execFileSync("bash", ["scripts/t3code-preflight.sh", "--require-sync-ledger", ...extraArgs], {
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
    execFileSync("git", ["init", "--bare", originBare], { env: gitEnv, stdio: "ignore" });

    const seed = join(work, "t3code-seed");
    mkdirSync(seed);
    git(seed, "init", "-b", "main");
    writeFileSync(join(seed, "a.txt"), "base\n");
    git(seed, "add", ".");
    git(seed, "commit", "-m", "initial upstream");
    const up1 = git(seed, "rev-parse", "HEAD");
    git(seed, "branch", "upstream/main", up1);

    // OpenGent patch on main
    writeFileSync(join(seed, "opengent.txt"), "og1\n");
    git(seed, "add", ".");
    git(seed, "commit", "-m", "feat(opengent): initial patch");

    // Advance upstream/main to up2, then merge via a PR branch + merge commit (simulating GitHub --merge)
    git(seed, "checkout", "upstream/main");
    writeFileSync(join(seed, "a.txt"), "up2\n");
    git(seed, "add", ".");
    git(seed, "commit", "-m", "upstream commit 2");
    const up2 = git(seed, "rev-parse", "HEAD");

    git(seed, "checkout", "-b", "chore/merge-upstream-20261214", "main");
    git(seed, "merge", "--no-ff", up2, "-m", "chore(t3code): merge upstream main");
    const pr1Tip = git(seed, "rev-parse", "HEAD");
    git(seed, "checkout", "main");
    git(seed, "merge", "--no-ff", pr1Tip, "-m", "Merge pull request #120 from opengent7/chore/merge-upstream-20261214");
    const sync1Merge = git(seed, "rev-parse", "HEAD");

    // Non-sync OpenGent follow-up PR merge commit on top of sync1Merge (matches real PR --merge shape)
    git(seed, "checkout", "-b", "fix/opengent-followup", "main");
    writeFileSync(join(seed, "opengent.txt"), "og2\n");
    git(seed, "add", ".");
    git(seed, "commit", "-m", "fix(opengent): non-sync follow-up");
    const followupPrTip = git(seed, "rev-parse", "HEAD");
    git(seed, "checkout", "main");
    git(seed, "merge", "--no-ff", followupPrTip, "-m", "Merge pull request #122 from opengent7/fix/opengent-followup");
    const followup1 = git(seed, "rev-parse", "HEAD");

    // Second upstream advance + merge
    git(seed, "checkout", "upstream/main");
    writeFileSync(join(seed, "a.txt"), "up3\n");
    git(seed, "add", ".");
    git(seed, "commit", "-m", "upstream commit 3");
    const up3 = git(seed, "rev-parse", "HEAD");

    git(seed, "checkout", "-b", "chore/merge-upstream-20261215", "main");
    git(seed, "merge", "--no-ff", up3, "-m", "chore(t3code): merge upstream main");
    const pr2Tip = git(seed, "rev-parse", "HEAD");
    git(seed, "checkout", "main");
    git(seed, "merge", "--no-ff", pr2Tip, "-m", "Merge pull request #121 from opengent7/chore/merge-upstream-20261215");
    const sync2Merge = git(seed, "rev-parse", "HEAD");

    git(seed, "remote", "add", "origin", originBare);
    git(seed, "push", "origin", "main", "upstream/main");

    // 2. Set up main repo fixture with scripts/t3code-preflight.sh and initialized t3code clone.
    const mainRepo = join(work, "opengent");
    mkdirSync(join(mainRepo, "scripts"), { recursive: true });
    writeFileSync(
      join(mainRepo, "scripts/t3code-preflight.sh"),
      readFileSync(join(root, "scripts/t3code-preflight.sh"), "utf8"),
      { mode: 0o755 },
    );
    git(mainRepo, "init", "-b", "main");
    execFileSync("git", ["clone", originBare, join(mainRepo, "t3code")], { env: gitEnv, stdio: "ignore" });
    git(join(mainRepo, "t3code"), "fetch", "origin", "+refs/heads/upstream/main:refs/remotes/origin/upstream/main");

    // Case A: Exact sync1Merge matches ledger (up2 / sync1Merge) -> PASS
    git(join(mainRepo, "t3code"), "checkout", "--detach", sync1Merge);
    writeLedger(mainRepo, { summaryUp: up2.slice(0, 10), rowUp: up2.slice(0, 10), rowGl: sync1Merge.slice(0, 10) });
    let res = runPreflight(mainRepo);
    assert.equal(res.status, 0, `expected PASS on exact sync merge, got: ${res.output}`);

    // Case B: Non-sync OpenGent follow-up commit on top of sync1Merge -> PASS (zero false positive)
    git(join(mainRepo, "t3code"), "checkout", "--detach", followup1);
    res = runPreflight(mainRepo);
    assert.equal(res.status, 0, `expected PASS on non-sync follow-up commit, got: ${res.output}`);

    // Case C: Newer upstream sync (sync2Merge) while ledger still lists sync1Merge -> FAIL
    git(join(mainRepo, "t3code"), "checkout", "--detach", sync2Merge);
    res = runPreflight(mainRepo);
    assert.notEqual(res.status, 0, "expected FAIL when ledger is stale after newer upstream merge");
    assert.match(res.output, /top ledger upstream baseline/);

    // Case D: Ledger updates upstream SHA to up3 but records pre-merge pr2Tip instead of sync2Merge -> FAIL
    writeLedger(mainRepo, { summaryUp: up3.slice(0, 10), rowUp: up3.slice(0, 10), rowGl: pr2Tip.slice(0, 10) });
    res = runPreflight(mainRepo);
    assert.notEqual(res.status, 0, "expected FAIL when ledger gitlink records pre-merge PR tip");
    assert.match(res.output, /top ledger gitlink/);

    // Case E: Ledger table updated to up3/sync2Merge, but summary paragraph still shows up2 -> FAIL
    writeLedger(mainRepo, { summaryUp: up2.slice(0, 10), rowUp: up3.slice(0, 10), rowGl: sync2Merge.slice(0, 10) });
    res = runPreflight(mainRepo);
    assert.notEqual(res.status, 0, "expected FAIL when summary paragraph disagrees with top ledger row");
    assert.match(res.output, /当前上游基线/);

    // Case F: Both table and summary updated to up3/sync2Merge -> PASS
    writeLedger(mainRepo, { summaryUp: up3.slice(0, 10), rowUp: up3.slice(0, 10), rowGl: sync2Merge.slice(0, 10) });
    res = runPreflight(mainRepo);
    assert.equal(res.status, 0, `expected PASS when table and summary match sync2Merge, got: ${res.output}`);

    // Case G: Offline fallback (no origin/upstream/main ref):
    //   G1: matching ledger on sync2Merge -> PASS
    //   G2: unrecorded merge-upstream commit after ledger gitlink -> FAIL
    //   G3: upstream baseline not an ancestor of ledger gitlink -> FAIL
    git(join(mainRepo, "t3code"), "update-ref", "-d", "refs/remotes/origin/upstream/main");
    res = runPreflight(mainRepo);
    assert.equal(res.status, 0, `expected PASS in offline mode when ledger matches sync2Merge, got: ${res.output}`);
    assert.match(res.output, /verified sync ledger \(offline\)/);

    writeLedger(mainRepo, { summaryUp: up2.slice(0, 10), rowUp: up2.slice(0, 10), rowGl: sync1Merge.slice(0, 10) });
    res = runPreflight(mainRepo);
    assert.notEqual(res.status, 0, "expected FAIL in offline mode on unrecorded merge-upstream commit");
    assert.match(res.output, /unrecorded upstream sync merge/);

    writeLedger(mainRepo, { summaryUp: up3.slice(0, 10), rowUp: up3.slice(0, 10), rowGl: sync1Merge.slice(0, 10) });
    res = runPreflight(mainRepo);
    assert.notEqual(res.status, 0, "expected FAIL when ledger upstream baseline is not an ancestor of ledger gitlink");
    assert.match(res.output, /not an ancestor of ledger gitlink/);

    // Case H: Online --require-pushed --require-sync-ledger automatically fetches origin/upstream/main
    writeLedger(mainRepo, { summaryUp: up3.slice(0, 10), rowUp: up3.slice(0, 10), rowGl: sync2Merge.slice(0, 10) });
    res = runPreflight(mainRepo, ["--require-pushed"]);
    assert.equal(res.status, 0, `expected PASS with --require-pushed fetching origin/upstream/main, got: ${res.output}`);
    assert.match(res.output, /verified sync ledger baseline=/);

    // Case I: --require-pushed fails closed if origin/upstream/main cannot be fetched
    git(originBare, "branch", "-D", "upstream/main");
    res = runPreflight(mainRepo, ["--require-pushed"]);
    assert.notEqual(res.status, 0, "expected fail-closed when --require-pushed cannot fetch origin/upstream/main");
    assert.match(res.output, /failed to fetch origin\/upstream\/main/);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("offline bundle copies sub2api-init-db.sh and Helm sub2api escapes redis password", () => {
  const buildScript = readFileSync(join(root, "scripts/build-offline-bundle.sh"), "utf8");
  assert.match(buildScript, /deploy\/helm\/opengent\/files\/sub2api-init-db\.sh.*\$OUT\/compose\//);

  const installScript = readFileSync(join(root, "deploy/offline/install.sh"), "utf8");
  const sedMatch = installScript.match(/sed '([^']+sub2api-init-db[^']+)'/);
  assert.ok(sedMatch, "expected sub2api-init-db sed rewrite in deploy/offline/install.sh");
  const rewrittenCompose = execFileSync(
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
      const okOut = execFileSync("sh", ["-c", script], {
        env: { ...process.env, REDIS_PASSWORD: 'p"a\\s$1' },
        encoding: "utf8",
      });
      assert.match(okOut, /requirepass "p\\"a\\\\s\$1"/);
      for (const badPw of ["bad\npass", "bad\rpass", "trailing\n"]) {
        assert.throws(
          () =>
            execFileSync("sh", ["-c", script], {
              env: { ...process.env, REDIS_PASSWORD: badPw },
              encoding: "utf8",
              stdio: ["ignore", "pipe", "pipe"],
            }),
          /must not contain newlines/,
        );
      }
    }
  }
});
