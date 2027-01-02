import { describe, expect, it } from "vite-plus/test";

import { readJsonSources } from "~/test/rawSources";

const modules = Object.fromEntries(
  Object.entries(
    readJsonSources<unknown>(import.meta.url, "./locales", {
      exclude: (rel) => !/^\.\/locales\/[^/]+\/[^/]+\.json$/.test(rel),
    }),
  ).map(([k, v]) => [k, { default: v }]),
);

function flatten(obj: unknown, prefix = ""): Array<[string, string]> {
  const out: Array<[string, string]> = [];
  for (const [k, v] of Object.entries(obj as Record<string, unknown>)) {
    const key = prefix ? `${prefix}.${k}` : k;
    if (typeof v === "string") out.push([key, v]);
    else if (v && typeof v === "object") out.push(...flatten(v, key));
  }
  return out;
}

const BANNED: Array<[locale: string, pattern: RegExp, preferred: string]> = [
  ["zh-CN", /运行端/, "Runtime"],
  ["zh-CN", /Break-?glass|紧急访问/, "受控访问"],
  ["zh-CN", /钉住|钉死/, "固定"],
  ["zh-CN", /智能体/, "Agent"],
  ["zh-CN", /执行目标/, "机器"],
  ["zh-CN", /虚拟 ?Key/, "模型 API Key"],
  ["zh-CN", /试炼/, "试验"],
  ["zh-CN", /夹具/, "录制样本"],
  ["zh-CN", /控制面/, "平台"],
  ["zh-CN", /ManagedPolicy/, "T3 受管策略"],
  ["zh-CN", /(?<!模型)(?<!平台)网关/, "模型网关或平台网关"],
  ["zh-CN", /信封加密/, "加密"],
  ["zh-CN", /总闸门/, "平台总开关"],
  ["zh-CN", /收敛为|上限收敛/, "限制为 / 上限限制"],
  ["zh-CN", /凭据代换|代换方式/, "平台转发"],
  ["zh-CN", /兼容模式供应商/, "兼容供应商"],
  ["zh-CN", /干跑/, "模拟运行"],
  ["zh-CN", /make\s+gen|prompt_regexes/, "不要在界面文案暴露开发命令或内部字段名"],
  [
    "zh-CN",
    /Gate B|selfcheck|og-init|init\.sock|通道 C|(?<![A-Za-z])River(?![A-Za-z])/,
    "界面文案不写内部组件名",
  ],
  ["en-US", /[Bb]reak-?[ -]?[Gg]lass/, "controlled access"],
  ["en-US", /\bvirtual keys?\b/i, "model API key"],
  ["en-US", /execution targets?/i, "machine"],
  ["en-US", /control[- ]plane/i, "the platform"],
  ["en-US", /ManagedPolicy/, "T3 managed policy"],
  ["en-US", /envelope-?encrypt/i, "encrypted"],
  ["en-US", /instance class/i, "size"],
  [
    "en-US",
    /\bmaster gate\b|\bdry[- ]run\b|\bmake gen\b|\bprompt_regexes\b/i,
    "plain operator terminology",
  ],
  [
    "en-US",
    /Gate B|selfcheck|og-init|init\.sock|channel c\b|\bRiver\b/i,
    "no internal component names",
  ],
];

describe("user-facing terminology stays unified", () => {
  it("keeps banned terms out of locale copy", () => {
    const failures: string[] = [];
    for (const [path, mod] of Object.entries(modules)) {
      const [, locale, file] = path.match(/\.\/locales\/([^/]+)\/([^/]+)$/)!;
      for (const [key, value] of flatten(mod.default)) {
        if (key.startsWith("commandKeywords.")) continue;
        for (const [loc, pattern, preferred] of BANNED) {
          if (loc !== locale) continue;
          if (pattern.test(value)) {
            failures.push(`${locale}/${file} ${key}: ${value.slice(0, 80)} (用「${preferred}」)`);
          }
        }
      }
    }
    expect(failures).toEqual([]);
  });
});
