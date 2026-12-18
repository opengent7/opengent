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
    expect(classifyModelFamily("grok-4.7")).toBe("Grok");
    expect(classifyModelFamily("doubao-seed-2.1-pro")).toBe("豆包");
    expect(classifyModelFamily("hunyuan-t1")).toBe("混元");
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

  it("ignores date/parameter numbers, deduplicates snapshots, and excludes non-chat models in latestPerFamily", () => {
    const catalog = [
      "claude-3-haiku-20240307",
      "claude-3-5-sonnet-20241022",
      "claude-sonnet-4-20250514",
      "claude-opus-5-5-20260501",
      "claude-opus-5-5",
      "claude-sonnet-5-5",
      "claude-haiku-5-5",
      "gpt-4-0125-preview",
      "gpt-4-32k",
      "gpt-4o-2024-08-06",
      "gpt-5-2025-08-07",
      "gpt-6.1-sol",
      "gpt-6.2-sol",
      "gpt-6.2-sol-2026-06-01",
      "gpt-6.2-astra",
      "text-embedding-3-large",
      "dall-e-3",
      "whisper-1",
      "gemma-3-27b-it",
      "gemini-2.5-flash-20250520",
      "gemini-2.5-pro-preview-05-06",
      "gemini-4-argon",
      "gemini-4-carbon",
      "gemini-4-hydrogen",
      "qwen-max-2025-01-25",
      "qwen2.5-72b-instruct",
      "qwen3-235b-a22b",
      "qwen-image-2.0",
      "qwen3.8-max",
      "deepseek-r1-0528",
      "deepseek-v3-0324",
      "deepseek-v4-flash-0731",
      "deepseek-v4-flash",
      "deepseek-v4-pro",
      "deepseek-v4.1-flash",
      "glm-4-air-250414",
      "glm-5.3",
      "glm-5.3-flash",
      "glm-5.4",
      "grok-2-1212",
      "grok-4.5",
      "grok-4.6",
      "grok-4.7",
      "abab6.5s-chat",
      "MiniMax-M2.5",
      "MiniMax-H3",
      "moonshot-v1-128k",
      "kimi-k3",
      "kimi-k3.1-pro",
    ];
    const picked = latestPerFamily(catalog, (id) => id);

    expect(picked).toEqual([
      "claude-opus-5-5",
      "claude-sonnet-5-5",
      "claude-haiku-5-5",
      "gpt-6.2-sol",
      "gpt-6.2-astra",
      "gpt-6.1-sol",
      "gemini-4-argon",
      "gemini-4-carbon",
      "gemini-4-hydrogen",
      "deepseek-v4.1-flash",
      "deepseek-v4-pro",
      "deepseek-v4-flash",
      "glm-5.4",
      "glm-5.3",
      "glm-5.3-flash",
      "qwen3.8-max",
      "qwen3-235b-a22b",
      "qwen2.5-72b-instruct",
      "grok-4.7",
      "grok-4.6",
      "grok-4.5",
      "MiniMax-H3",
      "MiniMax-M2.5",
      "kimi-k3.1-pro",
      "kimi-k3",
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
