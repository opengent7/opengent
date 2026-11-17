// 检查各语言的文案键一致（AGENTS.md §5）：locales/ 下每种语言的命名空间文件相同，每个文件的键集合相同，值都不为空。
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

const root = new URL("../src/i18n/locales/", import.meta.url).pathname;
const locales = readdirSync(root, { withFileTypes: true })
  .filter((d) => d.isDirectory())
  .map((d) => d.name)
  .sort();

function flatten(obj, prefix = "", out = new Map()) {
  for (const [k, v] of Object.entries(obj)) {
    const key = prefix ? `${prefix}.${k}` : k;
    if (v && typeof v === "object") flatten(v, key, out);
    else out.set(key, v);
  }
  return out;
}

const problems = [];
const files = new Set(locales.flatMap((l) => readdirSync(join(root, l))));
for (const file of [...files].sort()) {
  const keys = {};
  for (const l of locales) {
    try {
      keys[l] = flatten(JSON.parse(readFileSync(join(root, l, file), "utf8")));
    } catch (err) {
      problems.push(`${l}/${file}: ${err.code === "ENOENT" ? "missing" : err.message}`);
    }
  }
  for (const l of locales) {
    if (!keys[l]) continue;
    for (const [k, v] of keys[l]) {
      if (typeof v !== "string" || v.trim() === "") problems.push(`${l}/${file}: ${k} is empty`);
      for (const other of locales) {
        if (other !== l && keys[other] && !keys[other].has(k)) {
          problems.push(`${other}/${file}: missing key ${k}`);
        }
      }
    }
  }
}
if (problems.length) {
  console.error(`i18n key check failed:\n  ${problems.join("\n  ")}`);
  process.exit(1);
}
console.log(`i18n keys consistent across ${locales.join(", ")} (${files.size} namespace(s))`);
