import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  RequestDiagnosticsDrawer,
  sliceUtf8Bytes,
  utf8ByteLength,
} from "~/features/usage/components/RequestDiagnosticsDrawer";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
}));

afterEach(() => vi.restoreAllMocks());

type LlmRequest = components["schemas"]["LlmUsageRequest"];

const REQUEST: LlmRequest = {
  request_id: "lrq_diag_1",
  occurred_at: "2026-12-05T10:00:00Z",
  project_id: "prj_1",
  project_label: "Alpha",
  user_id: "usr_1",
  member_label: "Alice",
  requested_model: "claude-sonnet",
  status: "succeeded",
  error_class: "none",
  status_code: 200,
  latency_ms: 420,
  protocol_path: "model_gateway",
  input_tokens: 100,
  output_tokens: 50,
  cache_read_tokens: 0,
  usage_status: "complete",
};

function renderDrawer(request: LlmRequest = REQUEST) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return {
    qc,
    ...render(
      <QueryClientProvider client={qc}>
        <RequestDiagnosticsDrawer
          tenantId="tnt_1"
          tenantSlug="acme"
          request={request}
          onClose={vi.fn()}
        />
      </QueryClientProvider>,
    ),
  };
}

function hasLoneSurrogate(text: string): boolean {
  for (let i = 0; i < text.length; i += 1) {
    const code = text.charCodeAt(i);
    if (code >= 0xd800 && code <= 0xdbff) {
      const next = text.charCodeAt(i + 1);
      if (!(next >= 0xdc00 && next <= 0xdfff)) return true;
      i += 1;
    } else if (code >= 0xdc00 && code <= 0xdfff) {
      return true;
    }
  }
  return false;
}

describe("UTF-8 byte slicing helpers", () => {
  it.each([
    {
      name: "ASCII within 8192 bytes",
      input: "a".repeat(8192),
      maxBytes: 8192,
      expectedBytes: 8192,
      expectedTruncated: false,
      expectedLength: 8192,
    },
    {
      name: "ASCII exceeding 8192 bytes by 1",
      input: "a".repeat(8193),
      maxBytes: 8192,
      expectedBytes: 8192,
      expectedTruncated: true,
      expectedLength: 8192,
    },
    {
      name: "3-byte CJK string exceeding 8192 UTF-8 bytes despite < 8192 UTF-16 length",
      input: "文".repeat(4096),
      maxBytes: 8192,
      expectedBytes: 8190,
      expectedTruncated: true,
      expectedLength: 2730,
    },
    {
      name: "4-byte emoji surrogate pair straddling 8192-byte boundary",
      input: `${"a".repeat(8191)}😀`,
      maxBytes: 8192,
      expectedBytes: 8191,
      expectedTruncated: true,
      expectedLength: 8191,
    },
  ])("$name", ({ input, maxBytes, expectedBytes, expectedTruncated, expectedLength }) => {
    const res = sliceUtf8Bytes(input, maxBytes);
    expect(res.bytes).toBe(expectedBytes);
    expect(res.truncated).toBe(expectedTruncated);
    expect(res.text.length).toBe(expectedLength);
    expect(utf8ByteLength(res.text)).toBe(expectedBytes);
    expect(hasLoneSurrogate(res.text)).toBe(false);
  });
});

describe("RequestDiagnosticsDrawer", () => {
  it("renders payloads at or below 8 KB in full without progressive controls and copies full text", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });
    const smallBody = "x".repeat(8192);
    vi.spyOn(api.llmUsage, "listRequestAttempts").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.llmUsage, "getRequestPayload").mockResolvedValue({
      request_body_preview: smallBody,
      response_body_preview: "ok",
      request_truncated: false,
      response_truncated: false,
      pii_records: [],
    } as never);

    renderDrawer();
    await user.click(await screen.findByRole("button", { name: /查看请求内容/ }));
    const reqPreview = await screen.findByTestId("request-body-preview");
    expect(reqPreview.querySelector("pre")?.textContent).toBe(smallBody);
    expect(within(reqPreview).queryByRole("button", { name: "显示更多" })).not.toBeInTheDocument();
    expect(within(reqPreview).queryByRole("button", { name: "显示全部" })).not.toBeInTheDocument();

    await user.click(within(reqPreview).getByRole("button", { name: /复制/ }));
    expect(writeText).toHaveBeenCalledWith(smallBody);
  });

  it("enforces exact UTF-8 byte truncation without splitting CJK or emoji surrogate pairs while copying full text", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });
    const cjkRequest = "文".repeat(4096);
    const emojiBoundaryResponse = `${"a".repeat(8191)}😀`;
    vi.spyOn(api.llmUsage, "listRequestAttempts").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.llmUsage, "getRequestPayload").mockResolvedValue({
      request_body_preview: cjkRequest,
      response_body_preview: emojiBoundaryResponse,
      request_truncated: false,
      response_truncated: false,
      pii_records: [],
    } as never);

    renderDrawer();
    await user.click(await screen.findByRole("button", { name: /查看请求内容/ }));
    const reqPreview = await screen.findByTestId("request-body-preview");
    const resPreview = screen.getByTestId("response-body-preview");

    const reqRendered = reqPreview.querySelector("pre")?.textContent ?? "";
    expect(utf8ByteLength(reqRendered)).toBe(8190);
    expect(reqRendered.length).toBe(2730);
    expect(hasLoneSurrogate(reqRendered)).toBe(false);
    expect(reqPreview).toHaveTextContent("8,190 B");
    expect(reqPreview).toHaveTextContent("12,288 B");
    expect(within(reqPreview).getByRole("button", { name: "显示更多" })).toBeInTheDocument();

    const resRendered = resPreview.querySelector("pre")?.textContent ?? "";
    expect(utf8ByteLength(resRendered)).toBe(8191);
    expect(resRendered).toBe("a".repeat(8191));
    expect(hasLoneSurrogate(resRendered)).toBe(false);
    expect(resPreview).toHaveTextContent("8,191 B");
    expect(resPreview).toHaveTextContent("8,195 B");

    await user.click(within(reqPreview).getByRole("button", { name: /复制/ }));
    expect(writeText).toHaveBeenCalledWith(cjkRequest);

    await user.click(within(resPreview).getByRole("button", { name: /复制/ }));
    expect(writeText).toHaveBeenLastCalledWith(emojiBoundaryResponse);

    await user.click(within(reqPreview).getByRole("button", { name: "显示全部" }));
    expect(reqPreview.querySelector("pre")?.textContent).toBe(cjkRequest);
    expect(within(reqPreview).queryByRole("button", { name: "显示更多" })).not.toBeInTheDocument();
  });

  it("progressively batches mixed-height attempts in 30-item steps and virtualizes pii_records above 40 rows", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.llmUsage, "listRequestAttempts").mockResolvedValue({
      items: Array.from({ length: 80 }, (_, idx) =>
        idx % 2 === 0
          ? {
              attempt_id: `att_${idx}`,
              attempt_no: idx + 1,
              status: "failed",
              status_code: 502,
              error_class: "upstream_http",
              provider_id: "mgw_1",
              provider_name: `Provider ${idx}`,
              route_group_id: "mrg_1",
              route_group_name: "Primary Route",
              input_tokens: 1200,
              output_tokens: 340,
              cache_read_tokens: 500,
              cache_write_tokens: 100,
              reasoning_tokens: 200,
              web_search_requests: 2,
              cost_usd: "0.0123",
              continuation: true,
              wrote: true,
              content_route_source: "rule",
              content_route_rule_id: "rule-1",
              content_route_confidence: "exact_rule",
              matched_policy_ids: ["pol_1", "pol_2"],
              backend_trace_id: `trace-${idx}`,
            }
          : {
              attempt_id: `att_${idx}`,
              attempt_no: idx + 1,
              status: "failed",
              status_code: 503,
              provider_id: "mgw_1",
              provider_name: `Provider ${idx}`,
              matched_policy_ids: [],
              wrote: false,
              continuation: false,
            },
      ),
    } as never);
    vi.spyOn(api.llmUsage, "getRequestPayload").mockResolvedValue({
      request_body_preview: "",
      response_body_preview: "",
      request_truncated: false,
      response_truncated: false,
      pii_records: Array.from({ length: 120 }, (_, idx) => ({
        category: "email",
        placeholder: `[EMAIL_${idx}]`,
        masked_original: `u${idx}***@example.com`,
        count: idx + 1,
      })),
    } as never);

    renderDrawer();
    const timeline = await screen.findByTestId("request-attempts-timeline");
    expect(within(timeline).getByText("第 1 次尝试")).toBeInTheDocument();
    expect(within(timeline).getByText("第 30 次尝试")).toBeInTheDocument();
    expect(within(timeline).queryByText("第 31 次尝试")).not.toBeInTheDocument();

    await user.click(within(timeline).getByRole("button", { name: "显示更多" }));
    expect(within(timeline).getByText("第 60 次尝试")).toBeInTheDocument();
    expect(within(timeline).queryByText("第 61 次尝试")).not.toBeInTheDocument();

    await user.click(within(timeline).getByRole("button", { name: "显示更多" }));
    expect(within(timeline).getByText("第 80 次尝试")).toBeInTheDocument();
    expect(within(timeline).queryByRole("button", { name: "显示更多" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /查看请求内容/ }));
    const piiScroller = await screen.findByTestId("pii-records-scroller");
    expect(within(piiScroller).getByText("[EMAIL_0]")).toBeInTheDocument();
    expect(within(piiScroller).queryByText("[EMAIL_119]")).not.toBeInTheDocument();

    piiScroller.scrollTop = 32 * 115;
    fireEvent.scroll(piiScroller);
    await waitFor(() => expect(within(piiScroller).getByText("[EMAIL_119]")).toBeInTheDocument());
  });

  it("renders large upstream_error_detail through progressive PayloadBodyPreview and copies full text", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });
    const hugeError = `ERR:${"z".repeat(50_000)}`;
    vi.spyOn(api.llmUsage, "listRequestAttempts").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.llmUsage, "getRequestPayload").mockResolvedValue({
      request_body_preview: "",
      response_body_preview: "",
      request_truncated: false,
      response_truncated: false,
      upstream_error_detail: hugeError,
      pii_records: [],
    } as never);

    renderDrawer();
    await user.click(await screen.findByRole("button", { name: /查看请求内容/ }));
    const errPreview = await screen.findByTestId("upstream-error-detail-preview");
    const pre = errPreview.querySelector("pre");
    expect(pre?.textContent?.length).toBe(8192);
    expect(within(errPreview).getByRole("button", { name: "显示更多" })).toBeInTheDocument();

    await user.click(within(errPreview).getByRole("button", { name: /复制/ }));
    expect(writeText).toHaveBeenCalledWith(hugeError);

    await user.click(within(errPreview).getByRole("button", { name: "显示全部" }));
    expect(errPreview.querySelector("pre")?.textContent?.length).toBe(hugeError.length);
  });

  it("computes exact UTF-8 byte lengths for empty, ASCII, multi-byte, and emoji strings", () => {
    expect(utf8ByteLength("")).toBe(0);
    expect(utf8ByteLength("hello")).toBe(5);
    expect(utf8ByteLength("é")).toBe(2);
    expect(utf8ByteLength("中文")).toBe(6);
    expect(utf8ByteLength("😀🚀")).toBe(8);
    expect(utf8ByteLength("aé文😀")).toBe(10);
  });
});
