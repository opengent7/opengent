import { OpenGentApiError } from "@opengent/sdk";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { BuildLogViewer } from "~/features/custom-images/components/BuildLogViewer";

type Chunk = { seq: number; text: string };

function page(items: Chunk[], complete: boolean, status = "building") {
  return {
    items,
    next_seq: items.at(-1)?.seq ?? -1,
    complete,
    truncated: false,
    status,
  };
}

/** 可以逐步推送事件的 SSE 响应体。 */
function sseStream() {
  let controller!: ReadableStreamDefaultController<Uint8Array>;
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      controller = c;
    },
  });
  const enc = new TextEncoder();
  return {
    response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }),
    log: (c: Chunk) =>
      controller.enqueue(enc.encode(`id: ${c.seq}\nevent: log\ndata: ${JSON.stringify(c)}\n\n`)),
    end: (status: string) =>
      controller.enqueue(enc.encode(`event: end\ndata: ${JSON.stringify({ status })}\n\n`)),
    heartbeat: () => controller.enqueue(enc.encode(": heartbeat\n\n")),
    close: () => controller.close(),
  };
}

const logArea = () => screen.getByRole("log", { name: "构建日志" });

let scrollHeight = 0;

beforeEach(() => {
  scrollHeight = 0;
  Object.defineProperty(HTMLElement.prototype, "scrollHeight", {
    configurable: true,
    get: () => scrollHeight,
  });
});

afterEach(() => vi.restoreAllMocks());

it("reads finished logs page by page without opening a stream", async () => {
  const first = Array.from({ length: 64 }, (_, i) => ({ seq: i, text: `line ${i}\n` }));
  const logs = vi
    .spyOn(api.customImages, "getBuildLogs")
    .mockResolvedValueOnce(page(first, false))
    .mockResolvedValueOnce(page([{ seq: 64, text: "done\n" }], true, "failed"));
  const stream = vi.spyOn(api.raw, "GET");
  render(<BuildLogViewer tenant="acme" buildId="cib_1" />);

  expect(await screen.findByText("已结束")).toBeVisible();
  expect(logArea()).toHaveTextContent("line 0");
  expect(logArea()).toHaveTextContent("done");
  expect(logs).toHaveBeenNthCalledWith(
    2,
    expect.objectContaining({
      path: { build: "cib_1" },
      query: { after_seq: 63, limit: 64 },
    }),
  );
  expect(stream).not.toHaveBeenCalled();
  expect(screen.getByRole("button", { name: "下载" })).toBeEnabled();
});

it("follows a running build over SSE, reconnects from the last seq and stops at end", async () => {
  vi.spyOn(api.customImages, "getBuildLogs").mockResolvedValue(
    page(
      [
        { seq: 0, text: "[prepare] pulling base\n" },
        { seq: 1, text: "[build] step 1\n" },
      ],
      false,
    ),
  );
  const first = sseStream();
  const second = sseStream();
  const get = vi
    .spyOn(api.raw, "GET")
    .mockResolvedValueOnce({ response: first.response } as never)
    .mockResolvedValueOnce({ response: second.response } as never);
  render(<BuildLogViewer tenant="acme" buildId="cib_1" />);

  expect(await screen.findByText("实时")).toBeVisible();
  expect(get).toHaveBeenLastCalledWith(
    "/custom-image-builds/{build}/logs",
    expect.objectContaining({
      params: {
        path: { build: "cib_1" },
        query: { follow: true, after_seq: 1 },
        header: { "X-OpenGent-Tenant": "acme" },
      },
      parseAs: "stream",
    }),
  );
  act(() => {
    first.heartbeat();
    first.log({ seq: 2, text: "[build] step 2\n" });
  });
  await waitFor(() => expect(logArea()).toHaveTextContent("step 2"));

  // 连接断开（没有 end）：显示重新连接中，并从 seq 2 之后续传。
  act(() => first.close());
  expect(await screen.findByText("重新连接中")).toBeVisible();
  await waitFor(() => expect(get).toHaveBeenCalledTimes(2), { timeout: 2000 });
  expect(get.mock.calls[1]?.[1]).toMatchObject({ params: { query: { after_seq: 2 } } });

  act(() => {
    second.log({ seq: 2, text: "[build] step 2\n" }); // 重复送达的分块被丢弃
    second.log({ seq: 3, text: "[publish] pushed\n" });
    second.end("built");
  });
  expect(await screen.findByText("已结束")).toBeVisible();
  expect(logArea().textContent).toBe(
    "[prepare] pulling base\n[build] step 1\n[build] step 2\n[publish] pushed\n",
  );
  expect(get).toHaveBeenCalledTimes(2);
});

it("stops on permission errors instead of reconnecting", async () => {
  vi.spyOn(api.customImages, "getBuildLogs").mockRejectedValue(
    new OpenGentApiError(404, "NOT_FOUND", "not found"),
  );
  render(<BuildLogViewer tenant="acme" buildId="cib_gone" />);
  expect(await screen.findByText("构建不存在，或日志已过保留期。")).toBeVisible();
  expect(screen.getByText("无法读取")).toBeVisible();
});

it("scrolls to the newest output only while auto-scroll is on", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.customImages, "getBuildLogs").mockResolvedValue(
    page([{ seq: 0, text: "start\n" }], false),
  );
  const s = sseStream();
  vi.spyOn(api.raw, "GET").mockResolvedValue({ response: s.response } as never);
  render(<BuildLogViewer tenant="acme" buildId="cib_1" />);
  await screen.findByText("实时");

  scrollHeight = 500;
  act(() => s.log({ seq: 1, text: "more\n" }));
  await waitFor(() => expect(logArea().scrollTop).toBe(500));

  await user.click(screen.getByRole("switch", { name: "自动滚动" }));
  scrollHeight = 900;
  act(() => s.log({ seq: 2, text: "even more\n" }));
  await waitFor(() => expect(logArea()).toHaveTextContent("even more"));
  expect(logArea().scrollTop).toBe(500);
});
