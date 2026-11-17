// 检查文档中的相对链接与运行时 / 设计文档抬头"关联代码"中的路径都存在（docs/README.md：运行时文档必须和代码一致），
// 以及 design/、runtime/ 中的文档都列在 docs/README.md 的索引中。
// t3code/ 下的路径按主仓库记录的子模块提交检查；子模块未检出时跳过（CI 没有私有镜像的访问权限）。archive/ 不再维护，不检查。
// 用法：node scripts/check-doc-links.mjs（make lint 会执行）
import { execFileSync } from "node:child_process";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join, normalize } from "node:path";

const root = join(dirname(new URL(import.meta.url).pathname), "..");
process.chdir(root);

const t3Commit = (() => {
  try {
    if (!existsSync("t3code/.git")) return undefined;
    return execFileSync("git", ["ls-tree", "HEAD", "t3code"], { encoding: "utf8" }).split(/\s+/)[2];
  } catch {
    return undefined;
  }
})();

function exists(path) {
  if (!path.startsWith("t3code/")) return existsSync(path);
  if (!t3Commit) return true;
  try {
    execFileSync("git", ["-C", "t3code", "cat-file", "-e", `${t3Commit}:${path.slice(7)}`], {
      stdio: "ignore",
    });
    return true;
  } catch {
    return false;
  }
}

const markdown = (dir) =>
  readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory() ? (e.name === "archive" ? [] : markdown(join(dir, e.name))) : e.name.endsWith(".md") ? [join(dir, e.name)] : [],
  );
const files = [
  ...markdown("docs"),
  ...readdirSync(".").filter((f) => f.endsWith(".md")),
  "admin-web/README.md",
  ...["go", "python", "typescript"].map((l) => `sdk/${l}/README.md`),
  "server/internal/config/REFERENCE.md",
].filter(existsSync);

const problems = [];
for (const file of files) {
  const text = readFileSync(file, "utf8");
  for (const [, target] of text.matchAll(/\]\(([^)\s]+)\)/g)) {
    const path = target.split("#")[0];
    if (!path || /^[a-z][a-z0-9+.-]*:/i.test(path) || path.startsWith("<")) continue;
    if (path.startsWith("/")) {
      problems.push(`${file}: absolute link ${target}`);
      continue;
    }
    if (!exists(normalize(join(dirname(file), path)))) problems.push(`${file}: broken link ${target}`);
  }
  const header = text.match(/^> 关联代码：(.*)$/m);
  if (!header) continue;
  for (let item of header[1].split(/[、，,]/)) {
    item = item.replace(/（.*?）|\(.*?\)/g, "").replaceAll("`", "").trim();
    if (!item || item === "全仓库" || item.includes(" ") || /[*{]/.test(item)) continue;
    if (!exists(item.split("#")[0])) problems.push(`${file}: 关联代码 ${item} does not exist`);
  }
}
// docs/README.md 是文档入口：design/ 与 runtime/ 中的每篇文档都要列在索引中。
const index = readFileSync("docs/README.md", "utf8");
for (const dir of ["design", "runtime"]) {
  for (const name of readdirSync(join("docs", dir)).filter((f) => f.endsWith(".md"))) {
    if (!index.includes(`(${dir}/${name})`) && !index.includes(`\`${dir}/${name}\``)) {
      problems.push(`docs/README.md: ${dir}/${name} is not listed in the document index`);
    }
  }
}

if (problems.length) {
  console.error(`doc link check failed:\n  ${problems.join("\n  ")}`);
  process.exit(1);
}
console.log(`doc links ok (${files.length} files${t3Commit ? "" : ", t3code paths skipped"})`);
