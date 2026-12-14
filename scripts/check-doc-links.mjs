// 文档静态门禁（Layer 1，make lint 与 CI docs 任务自动执行）：
//   1. 相对链接与本地 Markdown #anchor 存在性校验（跳过代码块内示例与外部 URL）。
//   2. 抬头「关联代码」路径存在性（含 * 通配符至少命中 1 处）与条目上限（≤12）。
//   3. 抬头「最后核对」格式（含 YYYY-MM-DD、禁止堆积「此前」、长度 ≤220 字符）。
//   4. docs/design/ 与 docs/runtime/ 文件名前缀、目录与状态合法性、docs/README.md 索引及状态一致性。
//   5. docs/archive/ 全量归档索引完整性。
//   6. docs/design/decisions.md 与 docs/archive/decisions-archive.md 的 H2 决策编号（D-xxx）跨卷全局唯一性、双向修订回链与单条体量软告警。
//   7. 禁止活跃文档引用未入库笔记（用户待确认下）、已删除章节号（AGENTS.md §N）、已删除 skill（.agents/skills/shadcn）或已迁入 archive/ 的 docs/design/plan-* 旧路径。
//   8. 软规则非阻断告警：docs/runtime/ 单前缀超过 8 篇、docs/{design,runtime}/ 单行正文超过 1500 字符、decisions.md 单条超过 12 KB。
//   9. 支持 --require-t3code 强制校验 t3code/ 子模块路径（未传且未检出子模块时自动跳过）。
// 用法：node scripts/check-doc-links.mjs [--require-t3code]
import { execFileSync } from "node:child_process";
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join, normalize } from "node:path";

const root = join(dirname(new URL(import.meta.url).pathname), "..");
process.chdir(root);

const args = new Set(process.argv.slice(2));
const requireT3Code = args.has("--require-t3code");

const t3Commit = (() => {
  try {
    if (!existsSync("t3code/.git")) return undefined;
    return execFileSync("git", ["ls-tree", "HEAD", "t3code"], { encoding: "utf8" }).split(/\s+/)[2];
  } catch {
    return undefined;
  }
})();

if (requireT3Code && !t3Commit) {
  console.error("doc link check failed:\n  --require-t3code specified, but t3code submodule is not checked out");
  process.exit(1);
}

function exists(targetPath) {
  const clean = targetPath.replace(/\/+$/, "");
  if (!clean) return true;
  if (!clean.startsWith("t3code/")) return existsSync(clean);
  if (!t3Commit) return true;
  try {
    execFileSync("git", ["-C", "t3code", "cat-file", "-e", `${t3Commit}:${clean.slice(7)}`], {
      stdio: "ignore",
    });
    return true;
  } catch {
    return false;
  }
}

function matchSegment(name, pattern) {
  const escaped = pattern.replace(/[.+?^${}()|[\]\\]/g, "\\$&").replaceAll("*", ".*");
  return new RegExp(`^${escaped}$`).test(name);
}

// 轻量纯内置 glob 匹配（支持 * 与 **），返回是否至少命中 1 个真实路径。
function globHasMatch(pattern) {
  const clean = pattern.replace(/\/+$/, "");
  if (clean.startsWith("t3code/")) {
    if (!t3Commit) return true;
    const prefix = clean.slice(7).split("*")[0].replace(/\/+$/, "");
    return !prefix || exists(`t3code/${prefix}`);
  }
  const parts = clean.split("/").filter(Boolean);
  function walk(dir, idx) {
    if (idx === parts.length) return existsSync(dir);
    if (!existsSync(dir)) return false;
    let st;
    try {
      st = statSync(dir);
    } catch {
      return false;
    }
    if (!st.isDirectory()) return false;
    const seg = parts[idx];
    if (seg === "**") {
      if (walk(dir, idx + 1)) return true;
      for (const entry of readdirSync(dir, { withFileTypes: true })) {
        if (entry.isDirectory() && walk(join(dir, entry.name), idx)) return true;
      }
      return false;
    }
    if (!seg.includes("*")) {
      return walk(join(dir, seg), idx + 1);
    }
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      if (matchSegment(entry.name, seg)) {
        const next = join(dir, entry.name);
        if (idx === parts.length - 1) return true;
        if (entry.isDirectory() && walk(next, idx + 1)) return true;
      }
    }
    return false;
  }
  return walk(".", 0);
}

function walkMarkdown(dir, { skipDirs = new Set() } = {}) {
  if (!existsSync(dir)) return [];
  const out = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    if (entry.isDirectory()) {
      if (skipDirs.has(entry.name)) continue;
      out.push(...walkMarkdown(join(dir, entry.name), { skipDirs }));
    } else if (entry.name.endsWith(".md") || entry.name.endsWith(".html")) {
      out.push(join(dir, entry.name));
    }
  }
  return out;
}

// 剥离围栏代码块（``` / ~~~），避免示例代码中的假链接或假标题触发误报。
function stripFencedCodeBlocks(text) {
  const lines = text.split("\n");
  const kept = [];
  let fence = null;
  for (const line of lines) {
    const trimmed = line.trimStart();
    if (!fence) {
      const m = trimmed.match(/^(`{3,}|~{3,})/);
      if (m) {
        fence = m[1][0].repeat(m[1].length);
        kept.push("");
        continue;
      }
      kept.push(line);
    } else {
      if (trimmed.startsWith(fence) && trimmed.slice(fence.length).trim() === "") {
        fence = null;
      }
      kept.push("");
    }
  }
  return kept.join("\n");
}

// GitHub 兼容标题锚点（兼容中文、ASCII 标点与重名 -1/-2 后缀）。
function slugifyHeading(raw) {
  const plain = raw
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/`([^`]+)`/g, "$1")
    .replace(/[*_~]/g, "")
    .replace(/\s+#+\s*$/, "")
    .trim()
    .toLowerCase();
  return plain.replace(/[^\p{L}\p{N}\s_-]/gu, "").replace(/\s/g, "-");
}

const anchorCache = new Map();
function getAnchors(mdPath) {
  if (anchorCache.has(mdPath)) return anchorCache.get(mdPath);
  const anchors = new Set();
  if (!existsSync(mdPath)) {
    anchorCache.set(mdPath, anchors);
    return anchors;
  }
  const stripped = stripFencedCodeBlocks(readFileSync(mdPath, "utf8"));
  const counts = new Map();
  for (const line of stripped.split("\n")) {
    const m = line.match(/^#{1,6}\s+(.+)$/);
    if (m) {
      const base = slugifyHeading(m[1]);
      if (base) {
        const seen = counts.get(base) || 0;
        counts.set(base, seen + 1);
        anchors.add(seen === 0 ? base : `${base}-${seen}`);
      }
    }
    for (const idMatch of line.matchAll(/<(?:a|h[1-6]|div|span)\b[^>]*(?:id|name)=["']([^"']+)["']/gi)) {
      anchors.add(idMatch[1].toLowerCase());
    }
  }
  anchorCache.set(mdPath, anchors);
  return anchors;
}

function decodeFragment(frag) {
  try {
    return decodeURIComponent(frag).toLowerCase();
  } catch {
    return frag.toLowerCase();
  }
}

const files = Array.from(
  new Set([
    ...walkMarkdown("docs", { skipDirs: new Set(["archive"]) }),
    ...readdirSync(".").filter((f) => f.endsWith(".md")),
    "server/README.md",
    "admin-web/README.md",
    ...["go", "python", "typescript"].map((l) => `sdk/${l}/README.md`),
    "server/internal/config/REFERENCE.md",
    ...walkMarkdown(".agents/skills"),
    ...walkMarkdown(".factory"),
    ...walkMarkdown(".github"),
  ].filter(existsSync)),
).sort();

const problems = [];
const warnings = [];

for (const file of files) {
  const rawText = readFileSync(file, "utf8");
  const scanText = file.endsWith(".html") ? rawText : stripFencedCodeBlocks(rawText);

  // 1. 相对链接与 #anchor 校验
  const linkMatches = file.endsWith(".html")
    ? scanText.matchAll(/\bhref="([^"]+)"/g)
    : scanText.matchAll(/(?<!\!)\]\(([^)\s]+)\)/g);
  for (const [, target] of linkMatches) {
    const hashIdx = target.indexOf("#");
    const targetPath = hashIdx >= 0 ? target.slice(0, hashIdx) : target;
    const fragment = hashIdx >= 0 ? target.slice(hashIdx + 1) : "";
    if (/^[a-z][a-z0-9+.-]*:/i.test(targetPath) || targetPath.startsWith("<")) continue;
    if (targetPath.startsWith("/")) {
      problems.push(`${file}: absolute link ${target}`);
      continue;
    }
    const resolved = targetPath ? normalize(join(dirname(file), targetPath)) : file;
    if (!exists(resolved)) {
      problems.push(`${file}: broken link ${target}`);
      continue;
    }
    if (fragment && resolved.endsWith(".md") && !resolved.startsWith("t3code/")) {
      const anchors = getAnchors(resolved);
      const want = decodeFragment(fragment);
      if (!anchors.has(want)) {
        problems.push(`${file}: broken anchor ${target} (no heading '#${want}' in ${resolved})`);
      }
    }
  }

  if (file.endsWith(".html")) continue;

  // 2. 禁止未入库私有笔记与已删除 skill 引用（活跃文档全覆盖）
  if (rawText.includes("用户待确认下")) {
    problems.push(`${file}: forbidden reference to untracked note '用户待确认下'`);
  }
  if (rawText.includes(".agents/skills/shadcn")) {
    problems.push(`${file}: forbidden reference to deleted '.agents/skills/shadcn'`);
  }
  // 禁止已失效的 AGENTS.md §N 章节号（docs/design/decisions.md 为历史只追加记录，予以豁免）
  if (file !== "docs/design/decisions.md" && /\bAGENTS\.md §\d/.test(scanText)) {
    problems.push(`${file}: forbidden stale section reference 'AGENTS.md §N' (use section title or docs/runtime/ link)`);
  }
  // 禁止活跃文档以 docs/design/plan-*.md 反引号路径引用已迁入 docs/archive/ 的方案，并对超长单行正文输出非阻断软告警
  if (file.startsWith("docs/design/") || file.startsWith("docs/runtime/")) {
    const scanLines = scanText.split("\n");
    for (let i = 0; i < scanLines.length; i++) {
      const line = scanLines[i];
      for (const pm of line.matchAll(/`(docs\/design\/(plan-[a-z0-9-]+\.md))`/g)) {
        if (!existsSync(pm[1]) && existsSync(`docs/archive/${pm[2]}`)) {
          problems.push(`${file}:${i + 1}: stale path '${pm[1]}' (archived at docs/archive/${pm[2]})`);
        }
      }
      const trimmed = line.trimStart();
      if (!trimmed.startsWith("|") && !trimmed.startsWith("> **目录**") && line.length > 1500) {
        warnings.push(
          `WARN: ${file}:${i + 1} is ${line.length} chars (>1500 soft guideline; break into sub-bullets or table for readability)`,
        );
      }
    }
  }

  // 3. 抬头「关联代码」存在性与上限（≤12）校验
  const header = rawText.match(/^> 关联代码：(.*)$/m);
  if (header) {
    const items = header[1]
      .split(/[、，,]/)
      .map((s) => s.replace(/（.*?）|\(.*?\)/g, "").replaceAll("`", "").trim())
      .filter(Boolean);
    if (file.startsWith("docs/design/") || file.startsWith("docs/runtime/")) {
      if (items.length > 12) {
        problems.push(`${file}: 关联代码 has ${items.length} entries (max 12; use module-level paths)`);
      }
    }
    for (const item of items) {
      if (item === "全仓库" || item.includes(" ") || item.includes("{")) continue;
      const base = item.split("#")[0];
      if (base.includes("*")) {
        if (!globHasMatch(base)) {
          problems.push(`${file}: 关联代码 glob '${item}' matches no existing files`);
        }
      } else if (!exists(base)) {
        problems.push(`${file}: 关联代码 ${item} does not exist`);
      }
    }
  }
}

// 4. docs/design/ 与 docs/runtime/ 命名、抬头、状态与 docs/README.md 索引一致性校验
const VALID_PREFIXES = {
  design: ["prd-", "plan-", "research-"],
  runtime: ["spec-", "arch-", "ops-", "dev-", "guide-"],
};
const VALID_STATUSES = ["草稿", "进行中", "有效", "已完成", "已废弃"];
const ALLOWED_STATUS_BY_FILE = (dir, name) => {
  if (dir === "runtime") return ["有效"];
  if (name === "decisions.md") return ["有效"];
  if (name.startsWith("plan-")) return ["草稿", "进行中"];
  return ["草稿", "有效"];
};

const indexText = readFileSync("docs/README.md", "utf8");
const indexStatusMap = new Map();
for (const line of indexText.split("\n")) {
  const m = line.match(/^\|\s*\[[^\]]+\]\(((?:design|runtime|archive)\/[^)]+)\)\s*\|\s*([^|]+?)\s*\|/);
  if (m) {
    indexStatusMap.set(m[1], m[2].trim());
  }
}

function baseStatus(raw) {
  return raw.split(/[（(]/)[0].trim();
}

const runtimePrefixCounts = new Map();

for (const dir of ["design", "runtime"]) {
  const fullDir = join("docs", dir);
  if (!existsSync(fullDir)) continue;
  for (const name of readdirSync(fullDir).filter((f) => f.endsWith(".md")).sort()) {
    const relFromDocs = `${dir}/${name}`;
    const fullPath = join(fullDir, name);

    if (!indexText.includes(`(${relFromDocs})`) && !indexText.includes(`\`${relFromDocs}\``)) {
      problems.push(`docs/README.md: ${relFromDocs} is not listed in the document index`);
    }

    const allowedSpecial = dir === "design" && name === "decisions.md";
    if (!allowedSpecial) {
      const matchedPrefix = VALID_PREFIXES[dir].find((p) => name.startsWith(p));
      if (!matchedPrefix) {
        problems.push(`${fullPath}: filename must start with one of ${VALID_PREFIXES[dir].join(", ")}`);
      } else if (dir === "runtime") {
        runtimePrefixCounts.set(matchedPrefix, (runtimePrefixCounts.get(matchedPrefix) || 0) + 1);
      }
    }

    const head = readFileSync(fullPath, "utf8").split("\n").slice(0, 12);
    const statusLine = head.find((l) => l.startsWith("> 状态："));
    if (!statusLine) {
      problems.push(`${fullPath}: missing '> 状态：' header (${VALID_STATUSES.join("/")})`);
    } else {
      const rawStatus = statusLine.slice("> 状态：".length).trim();
      const status = baseStatus(rawStatus);
      const allowed = ALLOWED_STATUS_BY_FILE(dir, name);
      if (!VALID_STATUSES.includes(status)) {
        problems.push(`${fullPath}: invalid '> 状态：${rawStatus}' (must be ${VALID_STATUSES.join("/")})`);
      } else if (!allowed.includes(status)) {
        problems.push(`${fullPath}: status '${status}' is not allowed in docs/${dir}/ (allowed: ${allowed.join("/")}; archive completed/deprecated plans)`);
      }
      const indexedStatus = indexStatusMap.get(relFromDocs);
      if (indexedStatus && baseStatus(indexedStatus) !== status) {
        problems.push(`docs/README.md: status mismatch for ${relFromDocs} (index='${indexedStatus}', doc='${rawStatus}')`);
      }
    }

    const checkLine = head.find((l) => l.startsWith("> 最后核对："));
    if (!checkLine) {
      problems.push(`${fullPath}: missing '> 最后核对：' header`);
    } else {
      if (!/\b20\d{2}-\d{2}-\d{2}\b/.test(checkLine)) {
        problems.push(`${fullPath}: '> 最后核对：' must include a YYYY-MM-DD date`);
      }
      if (checkLine.includes("此前")) {
        problems.push(`${fullPath}: '> 最后核对：' must keep only the latest check (remove '此前…' history)`);
      }
      if (checkLine.length > 220) {
        problems.push(`${fullPath}: '> 最后核对：' is ${checkLine.length} chars (max 220)`);
      }
    }

    if (!head.some((l) => l.startsWith("> 关联代码："))) {
      problems.push(`${fullPath}: missing '> 关联代码：' header`);
    }
  }
}

// 5. docs/archive/ 归档文件须全部列在 docs/README.md 索引中
if (existsSync("docs/archive")) {
  for (const name of readdirSync("docs/archive").filter((f) => f.endsWith(".md") || f.endsWith(".html")).sort()) {
    const relFromDocs = `archive/${name}`;
    if (!indexText.includes(`(${relFromDocs})`) && !indexText.includes(`\`${relFromDocs}\``)) {
      problems.push(`docs/README.md: archived file ${relFromDocs} is not listed in the archive index`);
    }
  }
}

// 6. docs/design/decisions.md 与 docs/archive/decisions-archive.md 决策编号跨卷唯一性、双向回链与体量软告警
{
  const decisionFiles = ["docs/design/decisions.md", "docs/archive/decisions-archive.md"].filter(existsSync);
  const seenDecisions = new Map();
  const activeDecisions = new Map();

  for (const decFile of decisionFiles) {
    const lines = stripFencedCodeBlocks(readFileSync(decFile, "utf8")).split("\n");
    let cur = null;
    const flushCur = () => {
      if (!cur || decFile !== "docs/design/decisions.md") return;
      if (cur.bytes > 12288) {
        warnings.push(
          `WARN: ${decFile}: ${cur.id} (line ${cur.line}) is ${(cur.bytes / 1024).toFixed(1)} KB (>12 KB soft guideline; consider moving implementation details to docs/runtime/ or docs/design/plan-*)`,
        );
      }
    };

    for (let i = 0; i < lines.length; i++) {
      const line = lines[i];
      const m = line.match(/^##\s+(D-\d{3}[a-z]?)\b/);
      if (m) {
        flushCur();
        const id = m[1];
        if (seenDecisions.has(id)) {
          const prev = seenDecisions.get(id);
          problems.push(`${decFile}: duplicate decision ID ${id} at line ${i + 1} (first seen at ${prev.file}:${prev.line})`);
        } else {
          seenDecisions.set(id, { file: decFile, line: i + 1 });
        }
        cur = { id, line: i + 1, header: line, bytes: Buffer.byteLength(line) + 1 };
        if (decFile === "docs/design/decisions.md") {
          activeDecisions.set(id, cur);
        }
        continue;
      }
      if (/^##\s+/.test(line)) {
        flushCur();
        cur = null;
        continue;
      }
      if (cur) {
        cur.bytes += Buffer.byteLength(line) + 1;
      }
    }
    flushCur();
  }

  // 双向状态回链校验：较新决策标题声明修订/扩展/废弃较旧活跃决策时，旧决策标题须反向注明新编号
  for (const [id, info] of activeDecisions.entries()) {
    const srcNum = parseInt(id.slice(2), 10);
    const relMatches = [
      ...info.header.matchAll(
        /(废弃|取消|取代|替代|部分修订|补充修订|拟部分修订|修订|扩展|补充|细化)[^）)；;，,]*?(D-\d{3}[a-z]?(?:\s*[/、,，]\s*D-\d{3}[a-z]?)*)/g,
      ),
    ];
    for (const rm of relMatches) {
      for (const idm of rm[2].matchAll(/D-\d{3}[a-z]?/g)) {
        const dstId = idm[0];
        const dstNum = parseInt(dstId.slice(2), 10);
        if (dstId === id || dstNum >= srcNum) continue;
        const dst = activeDecisions.get(dstId);
        if (!dst) continue;
        if (!dst.header.includes(id)) {
          problems.push(
            `docs/design/decisions.md: ${id} (line ${info.line}) references ${dstId} in heading, but ${dstId} (line ${dst.line}) heading lacks a backlink to ${id}`,
          );
        }
      }
    }
  }
}

// 7. docs/runtime/ 单前缀软规则告警（>8 仅提醒，不阻断）
for (const [prefix, count] of runtimePrefixCounts.entries()) {
  if (count > 8) {
    warnings.push(`WARN: docs/runtime/ prefix '${prefix}*' has ${count} files (>8 soft guideline in docs/README.md)`);
  }
}

for (const w of warnings) {
  console.warn(w);
}

if (problems.length) {
  console.error(`doc link check failed (${problems.length} issues):\n  ${problems.join("\n  ")}`);
  process.exit(1);
}
console.log(`doc links ok (${files.length} files${t3Commit ? "" : ", t3code paths skipped"})`);
