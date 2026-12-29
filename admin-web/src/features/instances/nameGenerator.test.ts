import { describe, expect, it } from "vite-plus/test";

import {
  buildCreateInstanceSnippets,
  generateWorkspaceName,
} from "~/features/instances/nameGenerator";

function extractSingleQuotedArg(snippet: string, flag: string): string {
  const idx = snippet.indexOf(`${flag} '`);
  expect(idx, `missing flag ${flag}`).toBeGreaterThanOrEqual(0);
  let i = idx + flag.length + 2;
  let out = "";
  while (i < snippet.length) {
    if (snippet.startsWith(`'\\''`, i)) {
      out += "'";
      i += 4;
      continue;
    }
    if (snippet[i] === "'") return out;
    out += snippet[i];
    i++;
  }
  throw new Error(`unterminated single-quoted arg for ${flag}`);
}

describe("instance create helpers", () => {
  it("generates readable lowercase workspace names", () => {
    for (let i = 0; i < 20; i++) {
      expect(generateWorkspaceName()).toMatch(/^[a-z]+-[a-z]+-\d{2}$/);
    }
  });

  it("renders redacted cURL and executable ogctl tenant call createInstance snippets", () => {
    const body = {
      name: "amber-forge-42",
      project_id: "prj_web",
      instance_class: "standard-2c4g",
      target_id: "tgt_main",
      custom_image_id: "cim_1",
    };
    const snippets = buildCreateInstanceSnippets({
      tenant: "acme",
      origin: "https://opengent.example.com/",
      body,
    });

    expect(snippets.curl).toContain("'https://opengent.example.com/api/v1/instances'");
    expect(snippets.curl).toContain("'X-OpenGent-Tenant: acme'");
    expect(snippets.curl).toContain("<OPENGENT_TENANT_TOKEN>");
    expect(JSON.parse(extractSingleQuotedArg(snippets.curl, "-d"))).toEqual(body);

    expect(snippets.ogctl).toContain("ogctl tenant call createInstance");
    expect(snippets.ogctl).not.toContain("ogctl tenant instances create");
    expect(extractSingleQuotedArg(snippets.ogctl, "--tenant")).toBe("acme");
    expect(JSON.parse(extractSingleQuotedArg(snippets.ogctl, "--data"))).toEqual(body);
  });

  it("includes use_standard_image in both cURL and ogctl JSON payloads", () => {
    const body = {
      name: "dev-1",
      project_id: "prj_web",
      use_standard_image: true,
    };
    const snippets = buildCreateInstanceSnippets({
      tenant: "acme",
      origin: "https://opengent.example.com",
      body,
    });

    expect(JSON.parse(extractSingleQuotedArg(snippets.curl, "-d"))).toEqual(body);
    expect(JSON.parse(extractSingleQuotedArg(snippets.ogctl, "--data"))).toEqual(body);
  });

  it("safely single-quotes special characters, quotes, shell variables, newlines, and unicode", () => {
    const body = {
      name: `o'brien "$HOME" \`id\`\n测试`,
      project_id: "prj_1",
    };
    const snippets = buildCreateInstanceSnippets({
      tenant: "acme'org",
      origin: "https://opengent.example.com",
      body,
    });

    expect(extractSingleQuotedArg(snippets.ogctl, "--tenant")).toBe("acme'org");
    expect(JSON.parse(extractSingleQuotedArg(snippets.ogctl, "--data"))).toEqual(body);
    expect(JSON.parse(extractSingleQuotedArg(snippets.curl, "-d"))).toEqual(body);
  });
});
