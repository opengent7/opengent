import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { PluginKey } from "~/features/model-gateway/api";
import { ConnectorCompatNotice } from "~/features/model-gateway/components/ConnectorCompatNotice";
import { CONNECTOR_COMPAT, type ExternalPluginKey } from "~/features/model-gateway/connectorCompat";

afterEach(() => vi.restoreAllMocks());

// the known issues of each connector's compatibility record (server catalog/compatibility/<plugin_key>.json)
const ISSUES: Record<ExternalPluginKey, string[]> = {
  cliproxyapi: [
    "upstream_error_text_logged",
    "unknown_model_bad_request",
    "responses_continuation_unsupported",
  ],
  litellm: ["optional_deployment", "responses_continuation_unsupported"],
  "new-api": [
    "upstream_error_text_logged",
    "messages_stream_missing_stop",
    "responses_continuation_unsupported",
  ],
  sub2api: [
    "upstream_error_text_logged",
    "optional_deployment",
    "messages_dispatch_disabled",
    "responses_continuation_unsupported",
  ],
};

function mockCatalog(extra: Record<string, { code: string; summary: string }[]> = {}) {
  return vi.spyOn(api.modelGatewayPlugins, "list").mockResolvedValue({
    items: (Object.keys(ISSUES) as ExternalPluginKey[]).map((key) => ({
      plugin_key: key,
      compatibility: {
        locked_versions: [{ version: `${CONNECTOR_COMPAT[key].version}-catalog` }],
        known_issues: [
          ...ISSUES[key].map((code) => ({ code, summary: `SUMMARY_${code}` })),
          ...(extra[key] ?? []),
        ],
      },
    })) as never,
  });
}

function renderNotice(pluginKey: PluginKey) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ConnectorCompatNotice tenant="acme" pluginKey={pluginKey} />
    </QueryClientProvider>,
  );
}

it.each(Object.keys(CONNECTOR_COMPAT) as ExternalPluginKey[])(
  "shows the catalog's locked version and localized known issues for %s",
  async (key) => {
    mockCatalog();
    renderNotice(key);
    const list = await screen.findByTestId("connector-known-issues");
    const notice = screen.getByTestId("connector-compat");
    expect(notice).toHaveTextContent("兼容版本与已知情况");
    expect(notice).toHaveTextContent(`${CONNECTOR_COMPAT[key].version}-catalog`);
    expect(
      within(list)
        .getAllByRole("listitem")
        .map((li) => li.dataset.issue),
    ).toEqual(ISSUES[key]);
    // every code of the records has a localized text: no English summary shown
    expect(notice).not.toHaveTextContent("SUMMARY_");
  },
);

it("tells Sub2API admins to turn on allow_messages_dispatch and New API admins to convert in OpenGent", async () => {
  mockCatalog();
  const s2a = renderNotice("sub2api");
  const list = await screen.findByTestId("connector-known-issues");
  expect(list).toHaveTextContent("allow_messages_dispatch");
  expect(list).toHaveTextContent("只对 Messages 客户端冷却 30 分钟");
  expect(list).toHaveTextContent("按需部署");
  expect(list).toHaveTextContent("ops_system_logs");
  s2a.unmount();

  renderNotice("new-api");
  const nap = await screen.findByTestId("connector-known-issues");
  expect(nap).toHaveTextContent("message_stop");
  expect(nap).toHaveTextContent("conversion=opengent");
  expect(nap).toHaveTextContent("ERROR_LOG_ENABLED=false");
});

it("falls back to the record's summary for an issue without a localized text", async () => {
  mockCatalog({ cliproxyapi: [{ code: "something_new", summary: "A new backend quirk." }] });
  renderNotice("cliproxyapi");
  const list = await screen.findByTestId("connector-known-issues");
  expect(list).toHaveTextContent("A new backend quirk.");
  expect(list).toHaveTextContent("400 model_not_found");
});

it("keeps the static locked version when the catalog cannot be read", async () => {
  vi.spyOn(api.modelGatewayPlugins, "list").mockRejectedValue(new Error("down"));
  renderNotice("sub2api");
  expect(await screen.findByText(/暂时读不到插件目录中的已知情况/)).toBeInTheDocument();
  expect(screen.getByTestId("connector-compat")).toHaveTextContent(
    CONNECTOR_COMPAT.sub2api.version,
  );
});

it("shows nothing for the built-in kernel and does not read the catalog", () => {
  const list = mockCatalog();
  renderNotice("opengent");
  expect(screen.queryByTestId("connector-compat")).toBeNull();
  expect(list).not.toHaveBeenCalled();
});
