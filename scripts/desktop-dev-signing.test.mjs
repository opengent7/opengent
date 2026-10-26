import assert from "node:assert/strict";
import { randomBytes } from "node:crypto";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, statSync, writeFileSync, existsSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

const script = fileURLToPath(new URL("./desktop-dev-signing.sh", import.meta.url));
function run(command, args, options = {}) {
  return spawnSync(command, args, { encoding: "utf8", ...options });
}
function openssl(args) {
  const result = run("openssl", args);
  assert.equal(result.status, 0, result.stderr);
  return result.stdout;
}
function withDirectory(callback) {
  const dir = mkdtempSync(join(tmpdir(), "opengent-signing-test-"));
  try { callback(dir); } finally { rmSync(dir, { recursive: true, force: true }); }
}
function exportWindows(dir) {
  return run("bash", [script, "export-windows"], {
    env: { ...process.env, OPENGENT_DEV_SIGNING_DIR: dir },
  });
}

test("Windows export reuses the private-key container and exports only its public certificate", () => {
  withDirectory((dir) => {
    const password = randomBytes(24).toString("hex");
    const passwordPath = join(dir, "p12-password");
    writeFileSync(passwordPath, password, { mode: 0o600 });
    openssl(["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
      "-keyout", join(dir, "key.pem"), "-out", join(dir, "cert.pem"),
      "-subj", "/CN=OpenGent Test", "-addext", "extendedKeyUsage=codeSigning"]);
    openssl(["pkcs12", "-export", "-inkey", join(dir, "key.pem"), "-in", join(dir, "cert.pem"),
      "-keypbe", "PBE-SHA1-3DES", "-certpbe", "PBE-SHA1-3DES", "-macalg", "sha1",
      "-passout", `file:${passwordPath}`, "-out", join(dir, "signing.p12")]);
    const fingerprint = openssl(["x509", "-in", join(dir, "cert.pem"), "-noout", "-fingerprint", "-sha256"]);
    rmSync(join(dir, "key.pem"));
    rmSync(join(dir, "cert.pem"));
    for (let attempt = 0; attempt < 2; attempt++) {
      const result = exportWindows(dir);
      assert.equal(result.status, 0, result.stderr);
      assert.ok(!`${result.stdout}${result.stderr}`.includes(password));
      assert.deepEqual(readFileSync(join(dir, "signing.pfx")), readFileSync(join(dir, "signing.p12")));
      assert.equal(statSync(join(dir, "signing.pfx")).mode & 0o777, 0o600);
      assert.equal(openssl(["x509", "-inform", "DER", "-in", join(dir, "signing.cer"),
        "-noout", "-fingerprint", "-sha256"]), fingerprint);
      openssl(["pkcs12", "-in", join(dir, "signing.pfx"), "-passin", `file:${passwordPath}`, "-noout"]);
    }
    const certificate = readFileSync(join(dir, "signing.cer"));
    writeFileSync(passwordPath, "incorrect-password");
    assert.notEqual(exportWindows(dir).status, 0);
    assert.deepEqual(readFileSync(join(dir, "signing.cer")), certificate);
  });
});

test("Windows export fails without initialized material", () => {
  withDirectory((dir) => {
    const result = exportWindows(dir);
    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /run init first/);
    assert.ok(!existsSync(join(dir, "signing.pfx")));
  });
});
