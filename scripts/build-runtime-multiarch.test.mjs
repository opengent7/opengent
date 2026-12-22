import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const DETECTOR_SCRIPT = path.join(REPO_ROOT, "runtime", "scripts", "detect-controlled-access-v2.py");
const BUILD_SCRIPT = path.join(REPO_ROOT, "scripts", "build-runtime-multiarch.sh");
const DOCKERFILE = path.join(REPO_ROOT, "runtime", "Dockerfile");

function runDetector(args) {
  return execFileSync("python3", [DETECTOR_SCRIPT, ...args], {
    encoding: "utf8",
  }).trim();
}

function makeTarGz(archivePath, files) {
  execFileSync(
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
        tf.addfile(info, io.BytesIO(data))
`,
      archivePath,
      JSON.stringify(files),
    ],
    { encoding: "utf8" },
  );
}

test("detect-controlled-access-v2.py compiles cleanly and enforces fail-closed matrix across archives and unpacked dirs", () => {
  execFileSync(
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
    /runtime\/scripts\/detect-controlled-access-v2\.py/,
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

    makeTarGz(legacyArchive, {
      "dist/server.mjs": 'router.post("/api/opengent/sessions/revoke", handleRevoke);',
    });
    makeTarGz(v2ArchiveX64, {
      "dist/server.mjs":
        'router.post("/api/opengent/pairing/abort", h); const g = req.headers["x-opengent-expected-grant"];',
    });
    makeTarGz(v2ArchiveArm64, {
      "dist/a.cjs": 'const route = "/api/opengent/pairing/abort";',
      "dist/b.js": 'const hdr = "X-OpenGent-Expected-Grant";',
    });
    makeTarGz(abortOnlyArchive, {
      "dist/server.mjs": 'router.post("/api/opengent/pairing/abort", h);',
    });
    makeTarGz(headerOnlyArchive, {
      "dist/server.mjs": 'const hdr = "X-OpenGent-Expected-Grant";',
    });

    assert.equal(runDetector(["--archive", legacyArchive]), "false", "legacy archive => false");
    assert.equal(runDetector(["--archive", v2ArchiveX64]), "true", "single v2 archive => true");
    assert.equal(
      runDetector(["--archive", v2ArchiveX64, "--archive", v2ArchiveArm64]),
      "true",
      "dual-arch both v2 => true",
    );
    assert.equal(
      runDetector(["--archive", v2ArchiveX64, "--archive", legacyArchive]),
      "false",
      "mixed dual-arch (v2 + legacy) => false",
    );
    assert.equal(runDetector(["--archive", abortOnlyArchive]), "false", "abort-only marker => false");
    assert.equal(runDetector(["--archive", headerOnlyArchive]), "false", "header-only marker => false");
    assert.equal(runDetector(["--archive", missingArchive]), "false", "missing archive => false");

    const seaV2Archive = path.join(tmp, "t3-0.0.5-linux-x64.tar.gz");
    makeTarGz(seaV2Archive, {
      "t3-0.0.5-linux-x64/t3":
        '\x7fELF...router.post("/api/opengent/pairing/abort")...headers["X-OpenGent-Expected-Grant"]',
    });
    assert.equal(runDetector(["--archive", seaV2Archive]), "true", "SEA t3 binary v2 => true");

    const v2Dir = path.join(tmp, "opt-t3-v2");
    fs.mkdirSync(path.join(v2Dir, "dist"), { recursive: true });
    fs.writeFileSync(
      path.join(v2Dir, "t3"),
      '\x7fELF...const r = "/api/opengent/pairing/abort"; const h = "x-opengent-expected-grant";',
    );
    assert.equal(runDetector(["--dir", v2Dir]), "true", "unpacked v2 SEA binary dir => true");

    const legacyDir = path.join(tmp, "opt-t3-legacy");
    fs.mkdirSync(path.join(legacyDir, "dist"), { recursive: true });
    fs.writeFileSync(
      path.join(legacyDir, "dist", "server.mjs"),
      'const r = "/api/opengent/sessions/revoke";',
    );
    assert.equal(runDetector(["--dir", legacyDir]), "false", "unpacked legacy dir => false");

    const symlinkDir = path.join(tmp, "opt-t3-symlink");
    fs.mkdirSync(symlinkDir, { recursive: true });
    fs.symlinkSync(path.join(v2Dir, "t3"), path.join(symlinkDir, "t3"));
    assert.equal(runDetector(["--dir", symlinkDir]), "false", "symlinked t3 binary is ignored => false");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});
