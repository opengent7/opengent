import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { RequestDiagnosticsDrawer } from "~/features/usage/components/RequestDiagnosticsDrawer";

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
  return render(
    <QueryClientProvider client={qc}>
      <RequestDiagnosticsDrawer
        tenantId="tnt_1"
        tenantSlug="acme"
        request={request}
        onClose={vi.fn()}
      />
    </QueryClientProvider>,
  );
}

describe("RequestDiagnosticsDrawer", () => {
  it("renders payloads at or below 8 KB in full without progressive controls and copies full text", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });
    const smallBody = "x".repeat(4096);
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

  it("slices payloads above 8 KB progressively while CopyButton always copies the full raw body", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });
    const fullRequest = `${"R".repeat(8192)}${"M".repeat(16384)}${"E".repeat(4000)}`;
    const fullResponse = `${"S".repeat(8192)}${"Z".repeat(20000)}`;
    vi.spyOn(api.llmUsage, "listRequestAttempts").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.llmUsage, "getRequestPayload").mockResolvedValue({
      request_body_preview: fullRequest,
      response_body_preview: fullResponse,
      request_truncated: false,
      response_truncated: false,
      pii_records: [],
    } as never);

    renderDrawer();
    await user.click(await screen.findByRole("button", { name: /查看请求内容/ }));
    const reqPreview = await screen.findByTestId("request-body-preview");
    const resPreview = screen.getByTestId("response-body-preview");

    expect(reqPreview.querySelector("pre")?.textContent?.length).toBe(8192);
    expect(resPreview.querySelector("pre")?.textContent?.length).toBe(8192);

    await user.click(within(reqPreview).getByRole("button", { name: /复制/ }));
    expect(writeText).toHaveBeenCalledWith(fullRequest);

    await user.click(within(reqPreview).getByRole("button", { name: "显示更多" }));
    expect(reqPreview.querySelector("pre")?.textContent?.length).toBe(8192 + 16384);

    await user.click(within(reqPreview).getByRole("button", { name: "显示全部" }));
    expect(reqPreview.querySelector("pre")?.textContent?.length).toBe(fullRequest.length);
    expect(within(reqPreview).queryByRole("button", { name: "显示更多" })).not.toBeInTheDocument();

    await user.click(within(resPreview).getByRole("button", { name: /复制/ }));
    expect(writeText).toHaveBeenLastCalledWith(fullResponse);
  });

  it("virtualizes attempts above 30 cards and pii_records above 40 rows and updates on scroll", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.llmUsage, "listRequestAttempts").mockResolvedValue({
      items: Array.from({ length: 80 }, (_, idx) => ({
        attempt_id: `att_${idx}`,
        attempt_no: idx + 1,
        status: "failed",
        status_code: 502,
        provider_id: "mgw_1",
        provider_name: `Provider ${idx}`,
        matched_policy_ids: [],
        wrote: false,
        continuation: false,
      })),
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
    expect(within(timeline).queryByText("第 80 次尝试")).not.toBeInTheDocument();

    timeline.scrollTop = 152 * 75;
    fireEvent.scroll(timeline);
    await waitFor(() => expect(within(timeline).getByText("第 80 次尝试")).toBeInTheDocument());

    await user.click(screen.getByRole("button", { name: /查看请求内容/ }));
    const piiScroller = await screen.findByTestId("pii-records-scroller");
    expect(within(piiScroller).getByText("[EMAIL_0]")).toBeInTheDocument();
    expect(within(piiScroller).queryByText("[EMAIL_119]")).not.toBeInTheDocument();

    piiScroller.scrollTop = 32 * 115;
    fireEvent.scroll(piiScroller);
    await waitFor(() => expect(within(piiScroller).getByText("[EMAIL_119]")).toBeInTheDocument());
  });
});
