import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { runCheckI18n } from "../admin-web/scripts/check-i18n.mjs";

const repoRoot = resolve(fileURLToPath(new URL("..", import.meta.url)));

function withLocaleFixture(fn) {
  const dir = mkdtempSync(join(tmpdir(), "og-check-i18n-"));
  try {
    const root = join(dir, "locales");
    mkdirSync(join(root, "zh-CN"), { recursive: true });
    mkdirSync(join(root, "en-US"), { recursive: true });
    writeFileSync(
      join(root, "zh-CN", "common.json"),
      JSON.stringify({ actions: { save: "保存" }, "kebab-key": "值" }),
      "utf8",
    );
    writeFileSync(
      join(root, "en-US", "common.json"),
      JSON.stringify({ actions: { save: "Save" }, "kebab-key": "Value" }),
      "utf8",
    );
    fn({ dir, root, typesPath: join(dir, "i18next.d.ts") });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

test("check-i18n writes flat declarations and accepts both LF and CRLF equivalents", () => {
  withLocaleFixture(({ root, typesPath }) => {
    const writeRes = runCheckI18n({ root, typesPath, writeTypes: true });
    assert.equal(writeRes.ok, true);
    assert.equal(writeRes.wroteTypes, true);

    const lfRes = runCheckI18n({ root, typesPath });
    assert.equal(lfRes.ok, true);

    const lfContent = readFileSync(typesPath, "utf8");
    writeFileSync(typesPath, lfContent.replace(/\n/g, "\r\n"), "utf8");
    const crlfRes = runCheckI18n({ root, typesPath });
    assert.equal(crlfRes.ok, true);
  });
});

test("check-i18n ignores non-JSON files and nested subdirectories inside locale directories", () => {
  withLocaleFixture(({ root, typesPath }) => {
    writeFileSync(join(root, "zh-CN", ".DS_Store"), "junk", "utf8");
    mkdirSync(join(root, "en-US", "nested-dir"), { recursive: true });

    const writeRes = runCheckI18n({ root, typesPath, writeTypes: true });
    assert.equal(writeRes.ok, true);
    assert.equal(writeRes.namespaceCount, 1);

    const checkRes = runCheckI18n({ root, typesPath });
    assert.equal(checkRes.ok, true);
  });
});

test("check-i18n detects missing declarations, drift, and cross-locale key mismatches", () => {
  withLocaleFixture(({ root, typesPath }) => {
    const missingRes = runCheckI18n({ root, typesPath });
    assert.equal(missingRes.ok, false);
    assert.match(missingRes.error, /declaration drift/);

    assert.equal(runCheckI18n({ root, typesPath, writeTypes: true }).ok, true);
    writeFileSync(typesPath, `${readFileSync(typesPath, "utf8")}\n`, "utf8");
    const driftRes = runCheckI18n({ root, typesPath });
    assert.equal(driftRes.ok, false);
    assert.match(driftRes.error, /declaration drift/);

    writeFileSync(
      join(root, "en-US", "common.json"),
      JSON.stringify({ actions: { save: "Save" } }),
      "utf8",
    );
    const mismatchRes = runCheckI18n({ root, typesPath });
    assert.equal(mismatchRes.ok, false);
    assert.match(mismatchRes.error, /missing key kebab-key/);
  });
});

test("check-i18n CLI entrypoint runs when invoked via symlinked path", () => {
  const dir = mkdtempSync(join(tmpdir(), "og-check-i18n-cli-"));
  try {
    const symlinkPath = join(dir, "check-i18n-link.mjs");
    symlinkSync(join(repoRoot, "admin-web/scripts/check-i18n.mjs"), symlinkPath);
    const out = execFileSync(process.execPath, [symlinkPath], { encoding: "utf8" });
    assert.match(out, /i18n keys consistent across en-US, zh-CN/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
