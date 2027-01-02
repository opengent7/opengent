import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { PolicyApplication } from "~/features/agents/components/PolicyApplication";
import {
  MAX_PREVIEW_BYTES,
  MAX_PREVIEW_LINES,
  T3PolicyPreviewSheet,
  truncateJsonPreview,
} from "~/features/agents/components/T3PolicyPreviewSheet";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("~/features/access/useCan", () => ({
  useCan: () => true,
}));

const encoder = new TextEncoder();

function hasLoneSurrogate(text: string): boolean {
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code >= 0xd800 && code <= 0xdbff) {
      const next = text.charCodeAt(i + 1);
      if (!(next >= 0xdc00 && next <= 0xdfff)) return true;
      i++;
    } else if (code >= 0xdc00 && code <= 0xdfff) {
      return true;
    }
  }
  return false;
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("truncateJsonPreview boundary matrix", () => {
  const cases: {
    name: string;
    input: string;
    expectedTruncated: boolean;
    expectedLines?: number;
  }[] = [
    {
      name: "ASCII well under limit",
      input: JSON.stringify({ schemaVersion: 1, organization: "Acme" }, null, 2),
      expectedTruncated: false,
    },
    {
      name: "exact 16,384 ASCII bytes",
      input: "a".repeat(MAX_PREVIEW_BYTES),
      expectedTruncated: false,
    },
    {
      name: "16,385 ASCII bytes",
      input: "a".repeat(MAX_PREVIEW_BYTES + 1),
      expectedTruncated: true,
    },
    {
      name: "CJK multi-byte JSON exceeding 16,384 UTF-8 bytes despite < 16,384 UTF-16 code units",
      input: JSON.stringify({ description: "中".repeat(6000) }, null, 2),
      expectedTruncated: true,
    },
    {
      name: "Emoji 4-byte UTF-8 surrogate pairs exceeding 16,384 UTF-8 bytes",
      input: "🚀".repeat(5000),
      expectedTruncated: true,
    },
    {
      name: "exact 250 lines under byte limit",
      input: Array.from({ length: MAX_PREVIEW_LINES }, (_, i) => `line-${i}`).join("\n"),
      expectedTruncated: false,
      expectedLines: MAX_PREVIEW_LINES,
    },
    {
      name: "251 lines under byte limit",
      input: Array.from({ length: MAX_PREVIEW_LINES + 1 }, (_, i) => `line-${i}`).join("\n"),
      expectedTruncated: true,
      expectedLines: MAX_PREVIEW_LINES,
    },
  ];

  it.each(cases)("$name", ({ input, expectedTruncated, expectedLines }) => {
    const result = truncateJsonPreview(input);
    expect(result.truncated).toBe(expectedTruncated);
    expect(encoder.encode(result.text).byteLength).toBeLessThanOrEqual(MAX_PREVIEW_BYTES);
    expect(hasLoneSurrogate(result.text)).toBe(false);
    expect(result.text.split("\n").length).toBeLessThanOrEqual(MAX_PREVIEW_LINES);
    if (expectedLines !== undefined) {
      expect(result.text.split("\n")).toHaveLength(expectedLines);
    }
    if (!expectedTruncated) {
      expect(result.text).toBe(input);
    } else {
      expect(result.text.length).toBeGreaterThan(0);
      expect(result.text.length).toBeLessThan(input.length);
    }
  });
});

describe("T3PolicyPreviewSheet & PolicyApplication bounds", () => {
  it("bounds large policy.json previews to 16KB/250 lines while Copy JSON copies the full JSON", async () => {
    const bigPolicy = {
      schemaVersion: 1,
      mcpServers: Object.fromEntries(
        Array.from({ length: 400 }, (_, i) => [
          `server_${i}`,
          { url: `https://mcp-${i}.example.com/sse`, transport: "streamable-http" },
        ]),
      ),
    };
    const expectedFull = JSON.stringify(bigPolicy, null, 2);
    expect(encoder.encode(expectedFull).byteLength).toBeGreaterThan(MAX_PREVIEW_BYTES);

    vi.spyOn(api.instances, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.agents, "previewTenantT3Policy").mockResolvedValue({
      scope: "template",
      policy_json: bigPolicy,
      effective_digest: "sha256_big",
      desired_mcp_limitations: [],
      restart_required: false,
      locked_settings: [],
    } as never);

    const user = userEvent.setup();
    const writeText = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue(undefined);
    renderWithQueryClient(
      <T3PolicyPreviewSheet
        tenant="acme"
        open
        onOpenChange={() => {}}
        hasUnsavedChanges={false}
        draftValid
      />,
    );

    const pre = await screen.findByTestId("t3-policy-preview-json");
    const previewText = pre.textContent ?? "";
    expect(encoder.encode(previewText).byteLength).toBeLessThanOrEqual(MAX_PREVIEW_BYTES);
    expect(previewText.split("\n").length).toBeLessThanOrEqual(MAX_PREVIEW_LINES);
    expect(previewText.length).toBeLessThan(expectedFull.length);

    await user.click(screen.getByRole("button", { name: i18n.t("agents:t3Policy.preview.copy") }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(expectedFull));

    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:t3Policy.preview.showFullJson") }),
    );
    expect(pre.textContent).toBe(expectedFull);

    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:t3Policy.preview.showPreviewJson") }),
    );
    expect(pre.textContent).toBe(previewText);
  });

  it("batches PolicyApplication LimitationList at 50 items and expands cleanly on Show more", async () => {
    const limitations = Array.from({ length: 120 }, (_, i) => ({
      name: `mcp-${i}`,
      driver: "claudeAgent",
      reason: "tool_filter_unsupported",
    }));
    const user = userEvent.setup();

    const { container, rerender } = renderWithQueryClient(
      <PolicyApplication receipt={{ state: "loaded", mcp_limitations: limitations }} />,
    );

    expect(container.querySelectorAll("li")).toHaveLength(50);
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(container.querySelectorAll("li")).toHaveLength(100);

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(container.querySelectorAll("li")).toHaveLength(120);
    expect(screen.queryByRole("button", { name: i18n.t("common:actions.showMore") })).toBeNull();

    const nextLimitations = Array.from({ length: 80 }, (_, i) => ({
      name: `next-mcp-${i}`,
      driver: "codex",
      reason: "policy_disabled",
    }));
    rerender(<PolicyApplication receipt={{ state: "loaded", mcp_limitations: nextLimitations }} />);
    expect(container.querySelectorAll("li")).toHaveLength(50);

    rerender(<PolicyApplication receipt={{ state: "loaded", mcp_limitations: limitations }} />);
    expect(container.querySelectorAll("li")).toHaveLength(50);

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(container.querySelectorAll("li")).toHaveLength(100);

    const sameEndsDifferentInterior = limitations.map((item, idx) =>
      idx === 1 ? { ...item, name: "interior-changed" } : item,
    );
    rerender(
      <PolicyApplication
        receipt={{ state: "loaded", mcp_limitations: sameEndsDifferentInterior }}
      />,
    );
    expect(container.querySelectorAll("li")).toHaveLength(50);
    expect(screen.getByText("interior-changed")).toBeVisible();
  });

  it("caps T3PolicyPreviewSheet autocomplete options to 60 and avoids re-stringifying policy_json on typing", async () => {
    const instances = Array.from({ length: 200 }, (_, i) => ({
      id: `ins_${String(i).padStart(4, "0")}`,
      name: `box-${i}`,
      state: "running",
    }));
    const policyJson = { schemaVersion: 1, organization: "Acme", marker: "cached-json" };
    vi.spyOn(api.instances, "list").mockResolvedValue({ items: instances } as never);
    vi.spyOn(api.agents, "previewTenantT3Policy").mockResolvedValue({
      scope: "template",
      policy_json: policyJson,
      effective_digest: "sha256_cap",
      desired_mcp_limitations: [],
      restart_required: false,
      locked_settings: [],
    } as never);
    const stringifySpy = vi.spyOn(JSON, "stringify");
    const user = userEvent.setup();

    renderWithQueryClient(
      <T3PolicyPreviewSheet
        tenant="acme"
        open
        onOpenChange={() => {}}
        hasUnsavedChanges={false}
        draftValid
      />,
    );

    await screen.findByTestId("t3-policy-preview-json");
    const input = screen.getByLabelText(i18n.t("agents:t3Policy.preview.instanceLabel"));
    await user.click(input);
    const options = await screen.findAllByRole("option");
    expect(options).toHaveLength(60);

    stringifySpy.mockClear();
    await user.type(input, "ins_0199");
    expect(await screen.findByRole("option", { name: "box-199 (ins_0199)" })).toBeVisible();
    expect(stringifySpy).not.toHaveBeenCalledWith(policyJson, null, 2);
  });
});
