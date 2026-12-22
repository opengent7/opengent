import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";

const scriptPath = path.resolve("scripts/build-runtime-multiarch.sh");
const dockerfilePath = path.resolve("runtime/Dockerfile");

test("build-runtime-multiarch derives controlled_access_v2 strictly from verified T3 archives, never t3code checkout", () => {
  const script = fs.readFileSync(scriptPath, "utf8");
  assert.doesNotMatch(
    script,
    /t3code\/apps\/server\/src\/opengent\/RuntimeAccessHttp\.ts/,
    "build-runtime-multiarch.sh must never grep the outer t3code checkout for controlled_access_v2",
  );
  assert.match(script, /archive_supports_controlled_access_v2/);
  assert.match(script, /\/api\/opengent\/pairing\/abort/);
  assert.match(script, /x-opengent-expected-grant/);

  const dockerfile = fs.readFileSync(dockerfilePath, "utf8");
  assert.match(dockerfile, /detected_ca_v2/);
  assert.match(dockerfile, /\/api\/opengent\/pairing\/abort/);
  assert.match(dockerfile, /x-opengent-expected-grant/);

  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "og-ca-v2-test-"));
  try {
    const pyCheck = `
import io, os, sys, tarfile

def make_archive(path, files):
    with tarfile.open(path, "w:gz") as tf:
        for name, data in files.items():
            info = tarfile.TarInfo(name=name)
            info.size = len(data)
            tf.addfile(info, io.BytesIO(data))

def archive_supports_controlled_access_v2(archive_path):
    markers = (b"/api/opengent/pairing/abort", b"x-opengent-expected-grant")
    found = set()
    try:
        with tarfile.open(archive_path, "r:gz") as tf:
            for member in tf.getmembers():
                if len(found) == len(markers):
                    break
                if not member.isfile() or member.size > 32 * 1024 * 1024:
                    continue
                if not member.name.endswith((".js", ".mjs", ".cjs")):
                    continue
                fh = tf.extractfile(member)
                if fh is None:
                    continue
                data = fh.read().lower()
                for m in markers:
                    if m in data:
                        found.add(m)
    except Exception:
        return False
    return len(found) == len(markers)

base_dir = sys.argv[1]
old_tar = os.path.join(base_dir, "old.tar.gz")
new_tar = os.path.join(base_dir, "new.tar.gz")
partial_tar = os.path.join(base_dir, "partial.tar.gz")
make_archive(old_tar, {"opt/t3/dist/server.mjs": b"const r = '/api/opengent/sessions/revoke';"})
make_archive(new_tar, {"opt/t3/dist/server.mjs": b"const a = '/api/opengent/pairing/abort'; const h = 'X-OpenGent-Expected-Grant';"})
make_archive(partial_tar, {"opt/t3/dist/server.mjs": b"const a = '/api/opengent/pairing/abort';"})
assert archive_supports_controlled_access_v2(old_tar) is False
assert archive_supports_controlled_access_v2(new_tar) is True
assert archive_supports_controlled_access_v2(partial_tar) is False
assert archive_supports_controlled_access_v2(os.path.join(base_dir, "missing.tar.gz")) is False
print("OK")
`;
    const out = execFileSync("python3", ["-c", pyCheck, tmp], { encoding: "utf8" }).trim();
    assert.equal(out, "OK");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});
