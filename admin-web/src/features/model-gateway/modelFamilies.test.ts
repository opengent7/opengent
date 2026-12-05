import { describe, expect, it } from "vite-plus/test";

import {
  classifyModelFamily,
  displayHost,
  formatContextTokens,
  groupByModelFamily,
  isSinkableStrategy,
  latestPerFamily,
  parseBulkApiKeys,
  respellBaseUrl,
} from "~/features/model-gateway/modelFamilies";

describe("modelFamilies helpers", () => {
  it("respells Base URL across chat, responses, and anthropic protocols", () => {
    expect(respellBaseUrl("https://tokenrhythm.studio/v1", "chat", "anthropic")).toBe(
      "https://tokenrhythm.studio",
    );
    expect(respellBaseUrl("https://tokenrhythm.studio", "anthropic", "chat")).toBe(
      "https://tokenrhythm.studio/v1",
    );
    expect(respellBaseUrl("https://tokenrhythm.studio", "anthropic", "responses")).toBe(
      "https://tokenrhythm.studio/v1",
    );
    expect(respellBaseUrl("https://tokenrhythm.studio/v1/", "chat", "anthropic")).toBe(
      "https://tokenrhythm.studio",
    );
  });

  it("extracts display host safely", () => {
    expect(displayHost("https://tokenrhythm.studio/v1")).toBe("tokenrhythm.studio");
    expect(displayHost("not-a-url")).toBe("");
  });

  it("formats context token counts", () => {
    expect(formatContextTokens(1_000_000)).toBe("1M");
    expect(formatContextTokens(1_500_000)).toBe("1.5M");
    expect(formatContextTokens(200_000)).toBe("200K");
    expect(formatContextTokens(0)).toBe("");
    expect(formatContextTokens(undefined)).toBe("");
  });

  it("classifies, groups, and picks latest per model family", () => {
    expect(classifyModelFamily("deepseek-v4.1-flash-1017")).toBe("DeepSeek");
    expect(classifyModelFamily("GLM-5.3-Flash")).toBe("智谱");
    expect(classifyModelFamily("claude-sonnet-4-5")).toBe("Claude");
    expect(classifyModelFamily("gpt-5.4-codex")).toBe("OpenAI");
    expect(classifyModelFamily("qwen3-coder-plus")).toBe("Qwen");
    expect(classifyModelFamily("custom-internal-model")).toBe("other");

    const items = [
      { id: "deepseek-v2" },
      { id: "deepseek-v3" },
      { id: "deepseek-v3.2" },
      { id: "deepseek-v4.1-flash" },
      { id: "GLM-5.3" },
      { id: "GLM-4.7" },
    ];
    const groups = groupByModelFamily(items, (x) => x.id);
    expect(groups.map((g) => g.family)).toEqual(["DeepSeek", "智谱"]);
    expect(latestPerFamily(items, (x) => x.id).map((x) => x.id)).toEqual([
      "deepseek-v4.1-flash",
      "deepseek-v3.2",
      "deepseek-v3",
      "GLM-5.3",
      "GLM-4.7",
    ]);
  });

  it("parses bulk pasted API keys from lines, commas, and semicolons with deduplication", () => {
    expect(parseBulkApiKeys("sk-aaa\nsk-bbb, sk-ccc;sk-aaa\n  \n")).toEqual([
      "sk-aaa",
      "sk-bbb",
      "sk-ccc",
    ]);
  });

  it("identifies sinkable vs non-sinkable strategies matching backend", () => {
    expect(isSinkableStrategy("order")).toBe(true);
    expect(isSinkableStrategy("fastest")).toBe(true);
    expect(isSinkableStrategy("drain")).toBe(true);
    expect(isSinkableStrategy("rotate")).toBe(false);
    expect(isSinkableStrategy("weighted")).toBe(false);
    expect(isSinkableStrategy("manual")).toBe(false);
  });
});
