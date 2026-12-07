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

const docsFiles = (dir) =>
  readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory()
      ? e.name === "archive"
        ? []
        : docsFiles(join(dir, e.name))
      : e.name.endsWith(".md") || e.name.endsWith(".html")
        ? [join(dir, e.name)]
        : [],
  );
const files = [
  ...docsFiles("docs"),
  ...readdirSync(".").filter((f) => f.endsWith(".md")),
  "admin-web/README.md",
  ...["go", "python", "typescript"].map((l) => `sdk/${l}/README.md`),
  "server/internal/config/REFERENCE.md",
].filter(existsSync);

const problems = [];
for (const file of files) {
  const text = readFileSync(file, "utf8");
  const linkMatches = file.endsWith(".html")
    ? text.matchAll(/\bhref="([^"]+)"/g)
    : text.matchAll(/\]\(([^)\s]+)\)/g);
  for (const [, target] of linkMatches) {
    const path = target.split("#")[0];
    if (!path || /^[a-z][a-z0-9+.-]*:/i.test(path) || path.startsWith("<")) continue;
    if (path.startsWith("/")) {
      problems.push(`${file}: absolute link ${target}`);
      continue;
    }
    if (!exists(normalize(join(dirname(file), path)))) problems.push(`${file}: broken link ${target}`);
  }
  if (file.endsWith(".html")) continue;
  const header = text.match(/^> 关联代码：(.*)$/m);
  if (!header) continue;
  for (let item of header[1].split(/[、，,]/)) {
    item = item.replace(/（.*?）|\(.*?\)/g, "").replaceAll("`", "").trim();
    if (!item || item === "全仓库" || item.includes(" ") || /[*{]/.test(item)) continue;
    if (!exists(item.split("#")[0])) problems.push(`${file}: 关联代码 ${item} does not exist`);
  }
}
// docs/README.md 是文档入口：design/ 与 runtime/ 中的每篇文档都要列在索引中，遵守文件名前缀与三行状态抬头。
const VALID_PREFIXES = {
  design: ["prd-", "plan-", "research-"],
  runtime: ["spec-", "arch-", "ops-", "guide-"],
};
const VALID_STATUSES = ["草稿", "进行中", "有效", "已完成", "已废弃"];
const index = readFileSync("docs/README.md", "utf8");
for (const dir of ["design", "runtime"]) {
  const fullDir = join("docs", dir);
  if (!existsSync(fullDir)) continue;
  for (const name of readdirSync(fullDir).filter((f) => f.endsWith(".md"))) {
    if (!index.includes(`(${dir}/${name})`) && !index.includes(`\`${dir}/${name}\``)) {
      problems.push(`docs/README.md: ${dir}/${name} is not listed in the document index`);
    }
    const allowedSpecial = dir === "design" && name === "decisions.md";
    if (!allowedSpecial && !VALID_PREFIXES[dir].some((p) => name.startsWith(p))) {
      problems.push(`docs/${dir}/${name}: filename must start with one of ${VALID_PREFIXES[dir].join(", ")}`);
    }
    const head = readFileSync(join(fullDir, name), "utf8").split("\n").slice(0, 12);
    const statusLine = head.find((l) => l.startsWith("> 状态："));
    if (!statusLine || !VALID_STATUSES.some((s) => statusLine.startsWith(`> 状态：${s}`))) {
      problems.push(`docs/${dir}/${name}: missing or invalid '> 状态：' header (${VALID_STATUSES.join("/")})`);
    }
    if (!head.some((l) => l.startsWith("> 最后核对："))) {
      problems.push(`docs/${dir}/${name}: missing '> 最后核对：' header`);
    }
    if (!head.some((l) => l.startsWith("> 关联代码："))) {
      problems.push(`docs/${dir}/${name}: missing '> 关联代码：' header`);
    }
  }
}

if (problems.length) {
  console.error(`doc link check failed:\n  ${problems.join("\n  ")}`);
  process.exit(1);
}
console.log(`doc links ok (${files.length} files${t3Commit ? "" : ", t3code paths skipped"})`);
