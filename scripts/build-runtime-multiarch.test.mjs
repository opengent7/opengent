import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { promisify } from "node:util";
import fs from "node:fs";
import os, { availableParallelism } from "node:os";
import path from "node:path";
import { describe, test } from "node:test";
import { fileURLToPath } from "node:url";


const execFileAsync = promisify(execFile);

const MAX_CAPTURE_BYTES = 16 * 1024 * 1024;

function spawnAsync(cmd, args, opts = {}) {
  return new Promise((resolve, reject) => {
    const child = spawn(cmd, args, { ...opts, stdio: ["ignore", "pipe", "pipe"] });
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
  });
}

const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const DETECTOR_SCRIPT = path.join(REPO_ROOT, "runtime", "scripts", "detect-controlled-access-v2.py");
const BUILD_SCRIPT = path.join(REPO_ROOT, "scripts", "build-runtime-multiarch.sh");
const DOCKERFILE = path.join(REPO_ROOT, "runtime", "Dockerfile");

async function runDetector(args) {
  const { stdout } = await execFileAsync("python3", [DETECTOR_SCRIPT, ...args], {
    encoding: "utf8",
  });
  return stdout.trim();
}

async function makeTarGz(archivePath, files) {
  await execFileAsync(
    "python3",
    [
      "-c",
      `import io, json, sys, tarfile
out, spec = sys.argv[1], json.loads(sys.argv[2])
with tarfile.open(out, "w:gz") as tf:
    for name, body in spec.items():
        data = body.encode("utf-8")
        info = tarfile.TarInfo(name=name)
        info.size = len(data)
        if name.endswith("/t3"):
            info.mode = 0o755
        tf.addfile(info, io.BytesIO(data))
`,
      archivePath,
      JSON.stringify(files),
    ],
    { encoding: "utf8" },
  );
}

describe("scripts-suite: build-runtime-multiarch", { concurrency: Math.max(2, Math.min(6, availableParallelism())) }, () => {
test("detect-controlled-access-v2.py compiles cleanly and enforces fail-closed matrix across archives and unpacked dirs", async () => {
  await execFileAsync(
    "python3",
    [
      "-B",
      "-c",
      'import pathlib, sys; src = pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"); compile(src, sys.argv[1], "exec")',
      DETECTOR_SCRIPT,
    ],
    { encoding: "utf8" },
  );

  const buildScript = fs.readFileSync(BUILD_SCRIPT, "utf8");
  assert.doesNotMatch(
    buildScript,
    /grep.*t3code\/apps\/server/,
    "build-runtime-multiarch.sh must never derive controlled_access_v2 from outer t3code/ checkout",
  );
  assert.match(
    buildScript,
    /\$context_dir\/scripts\/detect-controlled-access-v2\.py/,
    "build-runtime-multiarch.sh must invoke shared runtime/scripts/detect-controlled-access-v2.py",
  );

  const dockerfile = fs.readFileSync(DOCKERFILE, "utf8");
  assert.match(
    dockerfile,
    /source=scripts\/detect-controlled-access-v2\.py,target=\/tmp\/detect-controlled-access-v2\.py,ro/,
    "runtime/Dockerfile must bind-mount scripts/detect-controlled-access-v2.py",
  );
  assert.match(
    dockerfile,
    /python3 \/tmp\/detect-controlled-access-v2\.py --dir \/opt\/t3/,
    "runtime/Dockerfile must execute /tmp/detect-controlled-access-v2.py --dir /opt/t3 (no brittle inline multiline python)",
  );

  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "og-ca-v2-test-"));
  try {
    const legacyArchive = path.join(tmp, "t3-0.0.1-linux-x64.tar.gz");
    const v2ArchiveX64 = path.join(tmp, "t3-0.0.2-linux-x64.tar.gz");
    const v2ArchiveArm64 = path.join(tmp, "t3-0.0.2-linux-arm64.tar.gz");
    const abortOnlyArchive = path.join(tmp, "t3-0.0.3-linux-x64.tar.gz");
    const headerOnlyArchive = path.join(tmp, "t3-0.0.4-linux-x64.tar.gz");
    const missingArchive = path.join(tmp, "does-not-exist.tar.gz");

    await makeTarGz(legacyArchive, {
      "dist/server.mjs": 'router.post("/api/opengent/sessions/revoke", handleRevoke);',
    });
    await makeTarGz(v2ArchiveX64, {
      "dist/server.mjs":
        'router.post("/api/opengent/pairing/abort", h); const g = req.headers["x-opengent-expected-grant"];',
    });
    await makeTarGz(v2ArchiveArm64, {
      "dist/a.cjs": 'const route = "/api/opengent/pairing/abort";',
      "dist/b.js": 'const hdr = "X-OpenGent-Expected-Grant";',
    });
    await makeTarGz(abortOnlyArchive, {
      "dist/server.mjs": 'router.post("/api/opengent/pairing/abort", h);',
    });
    await makeTarGz(headerOnlyArchive, {
      "dist/server.mjs": 'const hdr = "X-OpenGent-Expected-Grant";',
    });

    assert.equal(await runDetector(["--archive", legacyArchive]), "false", "legacy archive => false");
    assert.equal(await runDetector(["--archive", v2ArchiveX64]), "true", "single v2 archive => true");
    assert.equal(
      await runDetector(["--archive", v2ArchiveX64, "--archive", v2ArchiveArm64]),
      "true",
      "dual-arch both v2 => true",
    );
    assert.equal(
      await runDetector(["--archive", v2ArchiveX64, "--archive", legacyArchive]),
      "false",
      "mixed dual-arch (v2 + legacy) => false",
    );
    assert.equal(await runDetector(["--archive", abortOnlyArchive]), "false", "abort-only marker => false");
    assert.equal(await runDetector(["--archive", headerOnlyArchive]), "false", "header-only marker => false");
    assert.equal(await runDetector(["--archive", missingArchive]), "false", "missing archive => false");

    const seaV2Archive = path.join(tmp, "t3-0.0.5-linux-x64.tar.gz");
    await makeTarGz(seaV2Archive, {
      "t3-0.0.5-linux-x64/t3":
        '\x7fELF...router.post("/api/opengent/pairing/abort")...headers["X-OpenGent-Expected-Grant"]',
    });
    assert.equal(await runDetector(["--archive", seaV2Archive]), "true", "SEA t3 binary v2 => true");

    const v2Dir = path.join(tmp, "opt-t3-v2");
    fs.mkdirSync(path.join(v2Dir, "dist"), { recursive: true });
    fs.writeFileSync(
      path.join(v2Dir, "t3"),
      '\x7fELF...const r = "/api/opengent/pairing/abort"; const h = "x-opengent-expected-grant";',
    );
    assert.equal(await runDetector(["--dir", v2Dir]), "true", "unpacked v2 SEA binary dir => true");

    const legacyDir = path.join(tmp, "opt-t3-legacy");
    fs.mkdirSync(path.join(legacyDir, "dist"), { recursive: true });
    fs.writeFileSync(
      path.join(legacyDir, "dist", "server.mjs"),
      'const r = "/api/opengent/sessions/revoke";',
    );
    assert.equal(await runDetector(["--dir", legacyDir]), "false", "unpacked legacy dir => false");

    const symlinkDir = path.join(tmp, "opt-t3-symlink");
    fs.mkdirSync(symlinkDir, { recursive: true });
    fs.symlinkSync(path.join(v2Dir, "t3"), path.join(symlinkDir, "t3"));
    assert.equal(await runDetector(["--dir", symlinkDir]), "false", "symlinked t3 binary is ignored => false");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

// Run the actual Make/shell entry points with isolated, executable build stubs.
async function runtimeFixture(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "og-runtime-build-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const archives = path.join(root, "runtime/.build/t3-archive");
  for (const dir of [archives, "bin", "scripts", "server"]) {
    fs.mkdirSync(path.resolve(root, dir), { recursive: true });
  }
  for (const file of ["Makefile", "scripts/build-runtime-multiarch.sh", "scripts/t3-version.sh", "runtime/Dockerfile", "runtime/scripts"]) {
    fs.cpSync(path.join(REPO_ROOT, file), path.join(root, file), { recursive: true });
  }
  const rev = "0123456789";
  const version = "1.2.3-og-" + rev;
  for (const arch of ["amd64", "arm64"]) {
    const key = arch === "amd64" ? "x64" : arch;
    await makeTarGz(path.join(archives, 't3-' + version + '-linux-' + key + '.tar.gz'), {
      "pkg/t3": "/api/opengent/pairing/abort x-opengent-expected-grant",
      "pkg/client/index.html": "ok",
    });
    const bin = path.join(root, "runtime/.build/linux-" + arch);
    fs.mkdirSync(bin);
    for (const name of ["og-init", "runtime-agent"]) {
      fs.writeFileSync(path.join(bin, name), "stub", { mode: 0o755 });
    }
  }
  fs.writeFileSync(path.join(root, "bin/go"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  fs.writeFileSync(path.join(root, "bin/docker"), String.raw`#!/usr/bin/env python3
import json, os, pathlib, subprocess, sys
args = sys.argv[1:]
if args[:2] == ["buildx", "inspect"]:
    print(os.environ.get("DRIVER_TEXT", "Driver: docker-container"))
    if os.environ.get("LONG"):
        print("x" * (256 * 1024))
    sys.exit(int(os.environ.get("INSPECT_EXIT", "0")))
if args[:2] != ["buildx", "build"]:
    raise SystemExit("unexpected docker command")
with open("calls", "a") as log:
    print(json.dumps(args), file=log)
assert "--push" not in args
build = dict(args[i+1].split("=", 1) for i, item in enumerate(args) if item == "--build-arg")
if args[args.index("--target") + 1] != "runtime-metadata":
    for platform in args[args.index("--platform") + 1].split(","):
        dest = pathlib.Path(args[-1]).parent / platform.split("/")[1]
        subprocess.run([sys.executable, "runtime/scripts/verify-runtime-build-inputs.py", "--final",
                        "--manifest", str(dest / "runtime.json"), "--migrations-file", str(dest / "MIGRATIONS.json")],
                       env=build, check=True)
    sys.exit(0)
assert "-t" not in args and "--load" not in args
output = args[args.index("--output") + 1]
assert output.startswith("type=local,dest=")
dest = pathlib.Path(output.split("dest=", 1)[1])
dest.mkdir(exist_ok=True, parents=True)
platform = args[args.index("--platform") + 1]
assert platform in ["linux/amd64", "linux/arm64"]
version = build["T3_VERSION"]
source = dest / "SOURCE"
archive = list((pathlib.Path(args[-1]) / ".build/t3-archive").glob("*.tar.gz"))
source.write_text("archive t3-" + version + "-linux-x64.tar.gz" if archive else "npm t3@" + version)
manifest = dest / "runtime.json"
migrations = dest / "MIGRATIONS.json"
migrations.write_text("[1,2,178]")
subprocess.run([sys.executable, "runtime/scripts/write-runtime-manifest.py", build["RUNTIME_VERSION"], version,
                build.get("MIN_CLIENT_VERSION", ""), build["RUNTIME_FEATURES"],
                "--runtime-agent-version", build["RUNTIME_AGENT_VERSION"], "--settings-defaults-digest", build.get("SETTINGS_DEFAULTS_DIGEST", ""),
                "--migrations-file", str(migrations), "--controlled-access-v2=" + ("true" if archive else "false")],
               env=dict(os.environ, OPENGENT_T3_SOURCE_PATH=str(source), OPENGENT_MANIFEST_OUTPUT_PATH=str(manifest)), check=True)
if platform == "linux/arm64":
    data = json.loads(manifest.read_text())
    data.update(json.loads(os.environ.get("MUTATION", "{}")))
    manifest.write_text(json.dumps(data, indent=2, sort_keys=True) + "\n")
    if "RAW_MIGRATIONS" in os.environ:
        migrations.write_text(os.environ["RAW_MIGRATIONS"])
    if "RAW_MANIFEST" in os.environ:
        manifest.write_text(os.environ["RAW_MANIFEST"])
`, { mode: 0o755 });
  // Only replace publication planning and artifact fetching. The Make recipe and
  // publish-changed runtime branch must forward the original build arguments.
  fs.copyFileSync(path.join(REPO_ROOT, "scripts/publish-changed.sh"), path.join(root, "scripts/publish-changed.sh"));
  fs.writeFileSync(path.join(root, "scripts/detect-publish-targets.sh"), "#!/bin/sh\necho NEED_RUNTIME=1\n", { mode: 0o755 });
  fs.writeFileSync(path.join(root, "scripts/fetch-t3-runtime.sh"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  fs.writeFileSync(path.join(root, "bin/git"), '#!/bin/sh\ncase "$1" in\n' +
    '  rev-parse) echo 0123456789012345678901234567890123456789 ;;\n' +
    '  ls-tree) echo "160000 commit 0123456789012345678901234567890123456789 t3code" ;;\n' +
    '  *) exit 1 ;;\nesac\n', { mode: 0o755 });
  return async function run(env = {}, target = "", extra = []) {
    fs.rmSync(path.join(root, "calls"), { force: true });
    const cmd = target ? ["make", target, "RUNTIME_ARCH=arm64"] : ["bash", "scripts/build-runtime-multiarch.sh", "--image", "og/runtime:v1"];
    const result = await spawnAsync(cmd[0], [...cmd.slice(1), ...extra], {
      cwd: root,
      env: { PATH: path.join(root, "bin") + ":" + process.env.PATH, TMPDIR: root, T3_REV: rev, VERSION: "v1", SKIP_T3: "1", ...env },
    });
    const calls = fs.existsSync(path.join(root, "calls")) ? fs.readFileSync(path.join(root, "calls"), "utf8").trim().split("\n").map(JSON.parse) : [];
    return { ...result, calls, archives };
  };
}

test("both runtime entry points export real metadata for each platform before building", async (t) => {
  const run = await runtimeFixture(t);
  for (const target of ["runtime-image", "runtime-image-multiarch"]) {
    const { status, stderr, calls } = await run({ RUNTIME_BUILD_ARGS: '--build-arg "EXAMPLE=a b" --no-cache', LONG: "1" }, target);
    assert.equal(status, 0, stderr);
    assert.deepEqual(calls.slice(0, -1).map((args) => args[args.indexOf("--platform") + 1]),
      target === "runtime-image" ? ["linux/arm64"] : ["linux/amd64", "linux/arm64"]);
    for (const args of calls) assert.ok(args.includes("EXAMPLE=a b"));
    const final = calls.at(-1);
    assert.equal(final.includes("--load"), target === "runtime-image");
    for (const label of ["T3_V2_MIGRATIONS=1,2,178", "CONTROLLED_ACCESS_V2=true", "T3_V2_MIGRATIONS_KNOWN=true", "CONTROLLED_ACCESS_V2_KNOWN=true"]) {
      assert.ok(final.includes(label), label);
    }
  }
});

test("publish-changed forwards literal Runtime arguments and checks assertions", async (t) => {
  const run = await runtimeFixture(t);
  const literal = "EXAMPLE=$(error premature expansion) $(shell printf expanded) $(printf expanded) `printf expanded`";
  const args = "--target=base --build-arg MIN_CLIENT_VERSION=0.9 --build-arg RUNTIME_FEATURES=run_verify --build-arg '" + literal + "'";
  for (const result of [
    await run({ RUNTIME_BUILD_ARGS: args }, "publish-changed"),
    await run({}, "publish-changed", ["RUNTIME_BUILD_ARGS=" + args]),
  ]) {
    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.calls.length, 3);
    for (const call of result.calls) {
      assert.ok(call.includes(literal));
      assert.ok(call.includes("MIN_CLIENT_VERSION=0.9"));
      assert.ok(call.includes("RUNTIME_FEATURES=run_verify"));
    }
    assert.ok(result.calls.at(-1).includes("base"));
  }
  const conflict = await run({ RUNTIME_BUILD_ARGS: "--build-arg CONTROLLED_ACCESS_V2=false" }, "publish-changed");
  assert.notEqual(conflict.status, 0);
  assert.match(conflict.stderr, /CONTROLLED_ACCESS_V2 differs/);
  assert.equal(conflict.calls.length, 0);
});

test("Runtime features preserve first occurrence and empty sets across seed and final", async (t) => {
  const run = await runtimeFixture(t);
  for (const [raw, want] of [
    ["", ""], [" , , ", ""],
    [" run_verify, managed_policy,run_verify, ", "run_verify,managed_policy"],
    [Array(33).fill("managed_policy").join(","), "managed_policy"],
  ]) {
    const result = await run({
      RUNTIME_BUILD_ARGS: '--build-arg="RUNTIME_FEATURES=' + raw + '" --build-arg "MIN_CLIENT_VERSION= 0.9 "',
      RUNTIME_AGENT_VERSION: " v2 ", SETTINGS_DEFAULTS_DIGEST: " sha256:abc ",
    }, "runtime-image");
    assert.equal(result.status, 0, result.stderr);
    for (const call of result.calls) {
      for (const value of ["RUNTIME_FEATURES=" + want, "MIN_CLIENT_VERSION=0.9", "RUNTIME_AGENT_VERSION=v2", "SETTINGS_DEFAULTS_DIGEST=sha256:abc"]) {
        assert.ok(call.includes(value), value);
      }
    }
  }
  const unknown = await run({ RUNTIME_BUILD_ARGS: "--build-arg RUNTIME_FEATURES=unknown" }, "runtime-image");
  assert.notEqual(unknown.status, 0);
  assert.match(unknown.stderr, /unknown RUNTIME_FEATURES/);
});

test("bare metadata arguments read the caller environment before defaults and assertions", async (t) => {
  const run = await runtimeFixture(t);
  const inputs = {
    RUNTIME_VERSION: "v1", T3_VERSION: "1.2.3-og-0123456789", RUNTIME_AGENT_VERSION: "",
    MIN_CLIENT_VERSION: "0.9", SETTINGS_DEFAULTS_DIGEST: "sha256:abc", RUNTIME_FEATURES: "",
  };
  const evidence = {
    T3_V2_MIGRATIONS: "1,2,178", CONTROLLED_ACCESS_V2: "true",
    T3_V2_MIGRATIONS_KNOWN: "true", CONTROLLED_ACCESS_V2_KNOWN: "true",
  };
  const keys = [...Object.keys(inputs), ...Object.keys(evidence), "RUNTIME_MANIFEST_SHA256"];
  const args = keys.map((key, i) => (i % 2 ? "--build-arg=" : "--build-arg ") + key).join(" ");
  const defaults = await run({ RUNTIME_BUILD_ARGS: args }, "runtime-image");
  assert.equal(defaults.status, 0, defaults.stderr);
  assert.ok(defaults.calls.at(-1).includes("RUNTIME_FEATURES=trusted_issuer,mcp_assertion,ide:code-server,acp:qwen-code,agent-packages,managed_policy,provider_hot_reload"));
  const env = { ...inputs, ...evidence, RUNTIME_BUILD_ARGS: args };
  const result = await run(env, "runtime-image");
  assert.equal(result.status, 0, result.stderr);
  for (const call of result.calls) {
    for (const [key, value] of Object.entries(inputs)) assert.ok(call.includes(key + "=" + value), key);
  }
  for (const [key, value] of Object.entries(evidence)) {
    assert.ok(result.calls.at(-1).includes(key + "=" + value));
    assert.ok(!result.calls[0].some((arg) => arg.startsWith(key + "=")));
  }
  const hash = result.calls.at(-1).find((arg) => arg.startsWith("RUNTIME_MANIFEST_SHA256=")).split("=")[1];
  assert.equal((await run({ ...env, RUNTIME_MANIFEST_SHA256: hash }, "runtime-image")).status, 0);
  for (const [key, value] of Object.entries({
    RUNTIME_VERSION: "other", T3_VERSION: "other", T3_V2_MIGRATIONS: "1,2",
    CONTROLLED_ACCESS_V2: "false", T3_V2_MIGRATIONS_KNOWN: "false", CONTROLLED_ACCESS_V2_KNOWN: "false",
    RUNTIME_MANIFEST_SHA256: "bad",
  })) {
    const conflict = await run({ ...env, [key]: value }, "runtime-image");
    assert.notEqual(conflict.status, 0, key);
    assert.ok(conflict.stderr.includes(key + " differs"), conflict.stderr);
    assert.ok(conflict.calls.every((call) => call.includes("runtime-metadata")));
  }
});

test("inspect drains long output, uses the first driver, and preserves producer errors", async (t) => {
  const run = await runtimeFixture(t);
  for (const env of [{}, { LONG: "1" }, { DRIVER_TEXT: "Driver: docker-container\nDriver: docker" }]) {
    const result = await run(env);
    assert.equal(result.status, 0, result.stderr);
  }
  for (const env of [{ DRIVER_TEXT: "" }, { DRIVER_TEXT: "Name: local" }, { INSPECT_EXIT: "73", LONG: "1" }]) {
    const result = await run(env);
    assert.equal(result.status, env.INSPECT_EXIT ? 73 : 1, result.stderr);
    assert.match(result.stderr, /inspect|Driver/i);
    assert.equal(result.calls.length, 0);
  }
});

test("legacy target and build arguments, dry-run and local npm fallback", async (t) => {
  const run = await runtimeFixture(t);
  const preview = await run({ DRY_RUN: "1" }, "runtime-image-multiarch");
  assert.equal(preview.status, 0, preview.stderr);
  assert.match(preview.stdout, /--target runtime-metadata/);
  assert.match(preview.stdout, /--target full/);
  assert.equal(preview.calls.length, 0);
  const legacy = await run({
    RUNTIME_BUILD_ARGS: '--target=base --output type=oci,dest=runtime.tar --cache-to=type=local,dest=out --build-arg T3_V2_MIGRATIONS="[1,2,178]" --build-arg=CONTROLLED_ACCESS_V2=true --label "description=local build"',
    MIN_CLIENT_VERSION: "0.1.0", SETTINGS_DEFAULTS_DIGEST: "sha256:abc",
  });
  assert.equal(legacy.status, 0, legacy.stderr);
  assert.equal(legacy.calls.length, 3);
  for (const args of legacy.calls.slice(0, -1)) {
    assert.ok(!args.includes("--cache-to"));
    assert.ok(!args.includes("type=oci,dest=runtime.tar"));
    assert.ok(!args.some((arg) => arg.startsWith("T3_V2_MIGRATIONS=")));
  }
  const final = legacy.calls.at(-1);
  assert.ok(final.includes("description=local build"));
  assert.ok(final.includes("base"));
  assert.ok(final.includes("type=oci,dest=runtime.tar"));
  assert.ok(final.includes("T3_V2_MIGRATIONS=1,2,178"));
  fs.rmSync(legacy.archives, { recursive: true });
  const npm = await run({ DRIVER_TEXT: "Driver: docker" }, "runtime-image");
  assert.equal(npm.status, 0, npm.stderr);
  assert.ok(npm.calls.at(-1).includes("CONTROLLED_ACCESS_V2=false"));
  assert.ok(!npm.calls.at(-1).some((arg) => arg.includes("trusted_issuer")));
});

test("platform or explicit metadata conflicts stop before final build", async (t) => {
  const run = await runtimeFixture(t);
  for (const env of [
    { MUTATION: '{"controlled_access_v2":false}' },
    { MUTATION: '{"t3_v2_migrations":[1,3]}', RAW_MIGRATIONS: "[1,3]" },
    { MUTATION: '{"t3_version":"other"}' },
    { MUTATION: '{"settings_defaults_digest":"other"}' },
    { T3_V2_MIGRATIONS: "1,2" },
    { RUNTIME_BUILD_ARGS: "--build-arg CONTROLLED_ACCESS_V2=false" },
    { RUNTIME_BUILD_ARGS: "--label io.opengent.runtime.controlled_access_v2=false" },
    { RUNTIME_BUILD_ARGS: "--push" },
  ]) {
    const result = await run(env);
    assert.notEqual(result.status, 0, JSON.stringify(env));
    assert.ok(result.calls.every((args) => args.includes("runtime-metadata")), JSON.stringify(env));
  }
});

test("bounded migration evidence, required metadata and final-stage checks", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "og-runtime-evidence-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));
  const manifest = path.join(tmp, "runtime.json");
  const migrations = path.join(tmp, "MIGRATIONS.json");
  const script = path.join(REPO_ROOT, "runtime/scripts/verify-runtime-build-inputs.py");
  const env = { PATH: process.env.PATH, RUNTIME_VERSION: "v1", T3_VERSION: "1.0.0", RUNTIME_AGENT_VERSION: "v1", RUNTIME_FEATURES: "managed_policy" };
  const doc = { schema: 1, version: "v1", t3_version: "1.0.0", runtime_agent_version: "v1", min_client_version: "", settings_defaults_digest: "",
    features: ["managed_policy"], clis: {}, t3_v2_migrations: [1, 2], controlled_access_v2: false };
  function verify(args = ["--export", tmp], extra = {}) {
    return spawnAsync("python3", [script, ...args], { env: { ...env, ...extra } });
  }
  fs.writeFileSync(migrations, "[1,2]");
  fs.writeFileSync(manifest, JSON.stringify(doc));
  const valid = await verify();
  assert.equal(valid.status, 0, valid.stderr);
  const labels = Object.fromEntries(valid.stdout.trim().split("\n").map((line) => line.split("=")));
  assert.equal(labels.CONTROLLED_ACCESS_V2, "false");
  const finalArgs = ["--final", "--manifest", manifest, "--migrations-file", migrations];
  assert.equal((await verify(finalArgs, labels)).status, 0);
  assert.match((await verify(finalArgs)).stderr, /make runtime-image/);
  fs.writeFileSync(manifest, JSON.stringify({ ...doc, version: doc.t3_version }));
  const fallback = { RUNTIME_VERSION: "", RUNTIME_FEATURES: " managed_policy,managed_policy, " };
  const exported = await verify(undefined, fallback);
  assert.equal(exported.status, 0, exported.stderr);
  const fallbackLabels = Object.fromEntries(exported.stdout.trim().split("\n").map((line) => line.split("=")));
  assert.equal((await verify(finalArgs, { ...fallback, ...fallbackLabels })).status, 0);
  fs.writeFileSync(manifest, JSON.stringify(doc));
  for (const key of Object.keys(labels)) {
    assert.notEqual((await verify(finalArgs, { ...labels, [key]: "wrong" })).status, 0, key);
  }
  for (const value of ["0", "TRUE", "1", "False", "yes", " false"]) {
    assert.notEqual((await verify(undefined, { CONTROLLED_ACCESS_V2: value })).status, 0, value);
  }
  for (const key of Object.keys(doc)) {
    fs.writeFileSync(manifest, JSON.stringify({ ...doc, [key]: undefined }));
    assert.notEqual((await verify()).status, 0, key);
  }
  for (const value of [1, 0, null, "true", "false"]) {
    fs.writeFileSync(manifest, JSON.stringify({ ...doc, controlled_access_v2: value }));
    assert.notEqual((await verify()).status, 0, String(value));
  }
  for (const value of [[], [0], [true], [1.25], [1, 1], [2, 1], [-1], ["1"], Array.from({ length: 513 }, (_, i) => i + 1),
    Array.from({ length: 512 }, (_, i) => 10000000 + i)]) {
    fs.writeFileSync(manifest, JSON.stringify({ ...doc, t3_v2_migrations: value }));
    fs.writeFileSync(migrations, JSON.stringify(value));
    assert.notEqual((await verify()).status, 0, String(value.slice(0, 3)));
  }
  fs.writeFileSync(manifest, JSON.stringify(doc));
  for (const value of ["[1]", "[true,2]", "[1,2]" + " ".repeat(65536)]) {
    fs.writeFileSync(migrations, value);
    assert.notEqual((await verify()).status, 0);
  }
  fs.writeFileSync(migrations, "[1,2]");
  const serialized = JSON.stringify(doc);
  const duplicateSchema = `{"schema":1,${serialized.slice(1)}`;
  for (const raw of [serialized + " ".repeat(65536), duplicateSchema]) {
    fs.writeFileSync(manifest, raw);
    assert.notEqual((await verify()).status, 0);
  }
});

test("seed reads applied SQLite IDs and rejects empty, duplicate or invalid entries", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "og-runtime-sqlite-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));
  const db = path.join(tmp, "statev2.sqlite");
  const script = path.join(REPO_ROOT, "runtime/scripts/read-t3-migration-ids.py");
  for (const ids of [[178, 2, 1], [], [1, 1], [0], [-1], [1.5], ["1"], Array.from({ length: 513 }, (_, i) => i + 1)]) {
    await execFileAsync("python3", ["-c", String.raw`import json, sqlite3, sys
with sqlite3.connect(sys.argv[1]) as db:
    db.execute("CREATE TABLE IF NOT EXISTS effect_sql_migrations (migration_id)")
    db.execute("DELETE FROM effect_sql_migrations")
    db.executemany("INSERT INTO effect_sql_migrations VALUES (?)", [(i,) for i in json.loads(sys.argv[2])])
`, db, JSON.stringify(ids)]);
    const result = await spawnAsync("python3", [script, db]);
    if (ids[0] === 178) {
      assert.equal(result.status, 0, result.stderr);
      assert.deepEqual(JSON.parse(result.stdout), [1, 2, 178]);
    } else {
      assert.notEqual(result.status, 0);
    }
  }
});

test("scratch metadata stays small and base/full retain the identity helper and five CLI layers", () => {
  const dockerfile = fs.readFileSync(DOCKERFILE, "utf8");
  const scratch = dockerfile.split("FROM scratch AS runtime-metadata\n")[1].split("FROM runtime-seed AS base")[0];
  assert.deepEqual(scratch.trim().split("\n"), [
    "COPY --from=runtime-seed /opt/opengent/runtime.json /runtime.json",
    "COPY --from=runtime-seed /opt/t3/MIGRATIONS.json /MIGRATIONS.json",
  ]);
  const [base, full] = dockerfile.split("FROM runtime-seed AS base")[1].split("FROM base AS full");
  assert.match(base, /verify-runtime-build-inputs\.py --final[\s\S]*LABEL io\.opengent\.runtime\.schema/);
  const e2e = fs.readFileSync(path.join(REPO_ROOT, "deploy/e2e/runtime-test.Dockerfile"), "utf8");
  for (const stage of [base, e2e]) {
    assert.match(stage, /ln -s og-init \/opt\/opengent\/runtime\/og-identity/);
    assert.match(stage, /ln -s og-init \/opt\/opengent\/runtime\/og-tokendrop-client/);
  }
  const keys = ["claude-code", "codex", "opencode", "pi", "antigravity"];
  assert.deepEqual([...full.matchAll(/^COPY --link --from=cli-(\S+)/gm)].map((match) => match[1]), keys);
  assert.ok(full.includes('io.opengent.runtime.cli_order="' + keys.join(",") + '"'));
});

test("dry-run never tags or pushes and mixed archives fail before building", async (t) => {
  const run = await runtimeFixture(t);
  const preview = await run({ DRY_RUN: "1" }, "runtime-image-push");
  assert.equal(preview.status, 0, preview.stderr);
  assert.equal(preview.calls.length, 0);
  const arm = fs.readdirSync(preview.archives).find((name) => name.endsWith("-arm64.tar.gz"));
  await makeTarGz(path.join(preview.archives, arm), { "pkg/t3": "legacy", "pkg/client/index.html": "ok" });
  const mixed = await run();
  assert.notEqual(mixed.status, 0);
  assert.match(mixed.stderr, /controlled_access_v2 differs/);
  assert.equal(mixed.calls.length, 0);
});

test("offline writer distinguishes omitted evidence from explicit false and rejects invalid flags", async (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "og-runtime-writer-"));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));
  const source = path.join(tmp, "SOURCE");
  const output = path.join(tmp, "runtime.json");
  fs.writeFileSync(source, "archive t3-1.0.0-linux-x64.tar.gz");
  function write(...args) {
    return spawnAsync("python3", [path.join(REPO_ROOT, "runtime/scripts/write-runtime-manifest.py"),
      "v1", "1.0.0", "", "managed_policy", ...args], {
      encoding: "utf8", env: { PATH: process.env.PATH, OPENGENT_T3_SOURCE_PATH: source, OPENGENT_MANIFEST_OUTPUT_PATH: output },
    });
  }
  assert.equal((await write()).status, 0);
  const legacy = JSON.parse(fs.readFileSync(output, "utf8"));
  assert.equal(legacy.controlled_access_v2, undefined);
  assert.equal(legacy.t3_v2_migrations, undefined);
  assert.equal((await write("--controlled-access-v2=false", "--t3-v2-migrations=1,2")).status, 0);
  const current = JSON.parse(fs.readFileSync(output, "utf8"));
  assert.equal(current.controlled_access_v2, false);
  assert.deepEqual(current.t3_v2_migrations, [1, 2]);
  for (const arg of ["--controlled-access-v2=1", "--controlled-access-v2=TRUE", "--t3-v2-migrations=2,1",
    "--t3-v2-migrations=1,1", "--t3-v2-migrations=1,,2", "--t3-v2-migrations=[]", "--t3-v2-migrations="]) {
    assert.notEqual((await write(arg)).status, 0, arg);
  }
});
});
