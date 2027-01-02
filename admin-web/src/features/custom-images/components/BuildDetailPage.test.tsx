import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { CustomImage, CustomImageBuild } from "~/features/custom-images/api";
import { BuildDetailPage } from "~/features/custom-images/components/BuildDetailPage";
import type { BuildSearch } from "~/features/custom-images/search";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="#mock">{children}</a>,
  useMatch: () => undefined,
}));

const NOW = "2026-10-23T08:00:00Z";

const IMAGE: CustomImage = {
  id: "cim_1",
  key: "java-21",
  name: "Java 21",
  description: "",
  scope: "tenant",
  status: "active",
  latest_revision: 1,
  pending_revisions: 0,
  auto_rebuild: true,
  allowed_project_ids: [],
  verification: {},
  created_at: NOW,
  updated_at: NOW,
};

function makeBuild(over: Partial<CustomImageBuild> = {}): CustomImageBuild {
  return {
    id: "cib_1",
    custom_image_id: "cim_1",
    revision: 1,
    runtime_version_id: "rtv_1",
    base_image_ref: "registry.example.com/opengent/runtime@sha256:aa",
    platform: "linux/amd64",
    trigger: "manual",
    status: "succeeded",
    error_code: "",
    error: "",
    image_ref: "registry.example.com/opengent/t-acme/java-21@sha256:bb",
    added_bytes: 1024,
    scan_status: "passed",
    scan_summary: {},
    verification_status: "passed",
    stripped_files: [],
    log_bytes: 512,
    log_truncated: false,
    created_at: NOW,
    updated_at: NOW,
    ...over,
  };
}

function makeSseStream() {
  let controller!: ReadableStreamDefaultController<Uint8Array>;
  let cancelled = false;
  const enc = new TextEncoder();
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      controller = c;
      c.enqueue(enc.encode(": connected\n\n"));
    },
    cancel() {
      cancelled = true;
    },
  });
  return {
    response: new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } }),
    isCancelled: () => cancelled,
    log: (seq: number, text: string) =>
      controller.enqueue(
        enc.encode(`id: ${seq}\nevent: log\ndata: ${JSON.stringify({ seq, text })}\n\n`),
      ),
    end: (status: string) => {
      controller.enqueue(
        enc.encode(`event: end\ndata: ${JSON.stringify({ status, truncated: false })}\n\n`),
      );
      controller.close();
    },
  };
}

function renderBuildPage(initialTab: BuildSearch["tab"] = "overview") {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  function Harness() {
    const [search, setSearch] = useState<BuildSearch>({ tab: initialTab });
    return (
      <QueryClientProvider client={client}>
        <BuildDetailPage tenant="acme" buildId="cib_1" search={search} onSearchChange={setSearch} />
      </QueryClientProvider>
    );
  }
  return render(<Harness />);
}

beforeEach(() => {
  vi.spyOn(api.customImages, "get").mockResolvedValue(IMAGE);
  vi.spyOn(api.customImages, "listRevisions").mockResolvedValue({ items: [] });
  vi.spyOn(api.customImages, "getBuildScan").mockResolvedValue({
    build_id: "cib_1",
    scan_status: "passed",
    scan_db_version: "2026-10-23",
    summary: {},
    total: 0,
    truncated: false,
    vulnerabilities: [],
  });
  vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("BuildDetailPage", () => {
  it("preserves finished build logs across Overview -> Scan -> Overview without re-fetching", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "getBuild").mockResolvedValue(makeBuild({ status: "succeeded" }));
    const stream = makeSseStream();
    const rawGet = vi
      .spyOn(api.raw, "GET")
      .mockResolvedValueOnce({ response: stream.response } as never);
    const jsonGet = vi.spyOn(api.customImages, "getBuildLogs");

    renderBuildPage("overview");

    await waitFor(() => expect(rawGet).toHaveBeenCalledTimes(1));
    act(() => {
      stream.log(0, "[build] step 1\n");
      stream.log(1, "[build] done\n");
      stream.end("succeeded");
    });

    expect(await screen.findByText("已结束")).toBeVisible();
    expect(screen.getByRole("log", { name: "构建日志" })).toHaveTextContent("[build] done");

    await user.click(screen.getByRole("tab", { name: "漏洞" }));
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "漏洞" })).toHaveAttribute("aria-selected", "true"),
    );

    await user.click(screen.getByRole("tab", { name: "概览" }));
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "概览" })).toHaveAttribute("aria-selected", "true"),
    );
    expect(screen.getByRole("log", { name: "构建日志" })).toHaveTextContent("[build] step 1");
    expect(screen.getByRole("log", { name: "构建日志" })).toHaveTextContent("[build] done");
    expect(rawGet).toHaveBeenCalledTimes(1);
    expect(jsonGet).not.toHaveBeenCalled();
  });

  it("pauses live SSE while on the Scan tab and resumes from lastSeq on return to Overview", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "getBuild").mockResolvedValue(makeBuild({ status: "building" }));
    const first = makeSseStream();
    const second = makeSseStream();
    const rawGet = vi
      .spyOn(api.raw, "GET")
      .mockResolvedValueOnce({ response: first.response } as never)
      .mockResolvedValueOnce({ response: second.response } as never);

    renderBuildPage("overview");

    expect(await screen.findByText("实时")).toBeVisible();
    act(() => {
      first.log(0, "chunk-0\n");
      first.log(1, "chunk-1\n");
    });
    await waitFor(() =>
      expect(screen.getByRole("log", { name: "构建日志" })).toHaveTextContent("chunk-1"),
    );

    await user.click(screen.getByRole("tab", { name: "漏洞" }));
    await waitFor(() => expect(first.isCancelled()).toBe(true));
    expect(rawGet).toHaveBeenCalledTimes(1);

    await user.click(screen.getByRole("tab", { name: "概览" }));
    await waitFor(() => expect(rawGet).toHaveBeenCalledTimes(2));
    expect(rawGet.mock.calls[1]?.[1]).toMatchObject({
      params: { query: { follow: true, after_seq: 1 } },
    });

    act(() => {
      second.log(2, "chunk-2\n");
      second.end("succeeded");
    });
    expect(await screen.findByText("已结束")).toBeVisible();
    expect(screen.getByRole("log", { name: "构建日志" }).textContent).toBe(
      "chunk-0\nchunk-1\nchunk-2\n",
    );
  });

  it("does not fetch build logs when opening directly on the Scan tab until Overview is selected", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.customImages, "getBuild").mockResolvedValue(makeBuild({ status: "succeeded" }));
    const stream = makeSseStream();
    const rawGet = vi
      .spyOn(api.raw, "GET")
      .mockResolvedValueOnce({ response: stream.response } as never);

    renderBuildPage("scan");

    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "漏洞" })).toHaveAttribute("aria-selected", "true"),
    );
    expect(rawGet).not.toHaveBeenCalled();

    await user.click(screen.getByRole("tab", { name: "概览" }));
    await waitFor(() => expect(rawGet).toHaveBeenCalledTimes(1));
    act(() => {
      stream.log(0, "loaded-on-demand\n");
      stream.end("succeeded");
    });
    expect(await screen.findByText("已结束")).toBeVisible();
    expect(screen.getByRole("log", { name: "构建日志" })).toHaveTextContent("loaded-on-demand");
  });

  it("unmounts StrippedFilesCard while on Scan tab and scrolls fixed-height windowed 3,000 stripped files to the last item on Overview", async () => {
    const user = userEvent.setup();
    const longPath = `/usr/local/lib/${"nested-dir/".repeat(12)}deep-binary`;
    const stripped = Array.from({ length: 3000 }, (_, i) =>
      i === 2 ? longPath : `/usr/local/bin/file-${i}`,
    );
    vi.spyOn(api.customImages, "getBuild").mockResolvedValue(
      makeBuild({ status: "succeeded", stripped_files: stripped }),
    );
    const stream = makeSseStream();
    vi.spyOn(api.raw, "GET").mockResolvedValue({ response: stream.response } as never);

    renderBuildPage("scan");
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "漏洞" })).toHaveAttribute("aria-selected", "true"),
    );
    expect(
      document.querySelectorAll(
        'ul[aria-label="已去除特殊权限（setuid / setgid 或文件能力）的文件"] li',
      ),
    ).toHaveLength(0);

    await user.click(screen.getByRole("tab", { name: "概览" }));
    const list = await screen.findByRole("list", {
      name: "已去除特殊权限（setuid / setgid 或文件能力）的文件",
    });
    const renderedLis = list.querySelectorAll("li");
    expect(renderedLis.length).toBeGreaterThan(0);
    expect(renderedLis.length).toBeLessThan(60);
    expect(renderedLis[0]).toHaveClass("h-6", "whitespace-nowrap");
    expect(screen.queryByText("/usr/local/bin/file-2999")).toBeNull();

    const scroller = list.parentElement!;
    const anchor = scroller.querySelector('[data-slot="stripped-files-width-anchor"]');
    expect(anchor?.textContent).toBe(longPath);

    scroller.scrollTop = 3000 * 24;
    fireEvent.scroll(scroller);
    await act(async () => {
      await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
    });

    expect(await screen.findByText("/usr/local/bin/file-2999")).toBeVisible();
    expect(anchor?.textContent).toBe(longPath);
  });
});
