import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { RuntimesPage } from "~/features/platform/components/RuntimesPage";
import { missingTrustedIssuer } from "~/features/platform/runtimeFeatures";
import { i18n } from "~/i18n";

vi.mock("~/features/platform/components/RuntimeRolloutsSection", () => ({
  RuntimeRolloutsSection: () => null,
}));

type Runtime = components["schemas"]["RuntimeVersion"];

const RUNTIME: Runtime = {
  id: "rtv_1",
  version: "0.4.0",
  image: `registry.example.com/opengent/runtime@sha256:${"a".repeat(64)}`,
  t3_version: "0.0.46",
  runtime_agent_version: "0.4.0",
  min_client_version: "",
  agent_constraints: {},
  features: ["trusted_issuer", "acp:qwen-code"],
  status: "published",
  is_default: true,
  blocked_reason: "",
  created_at: "2026-10-20T08:00:00Z",
};

const label = (key: "trusted_issuer" | "mcp_assertion" | "acp_qwen_code" | "ide_code_server") =>
  i18n.t(`platform:runtimes.features.items.${key}.label`);

function setup(items: Runtime[] = [RUNTIME]) {
  vi.spyOn(api.runtimes, "list").mockResolvedValue({ items });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <RuntimesPage />
    </QueryClientProvider>,
  );
}

async function openAddDialog() {
  await userEvent.click(
    await screen.findByRole("button", { name: i18n.t("platform:runtimes.add") }),
  );
  return screen.findByRole("dialog");
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("missingTrustedIssuer", () => {
  it.each([
    [[], false],
    [["trusted_issuer"], false],
    [["mcp_assertion"], true],
    [["mcp_assertion", "trusted_issuer"], false],
    [["acp:qwen-code", "mcp_assertion"], true],
  ] as const)("%j -> %s", (features, want) => {
    expect(missingTrustedIssuer(features)).toBe(want);
  });
});

describe("RuntimesPage compatibility", () => {
  it("shows the compatible agent ranges of each runtime", async () => {
    setup([
      RUNTIME,
      {
        ...RUNTIME,
        id: "rtv_2",
        version: "0.5.0",
        is_default: false,
        agent_constraints: { codex: ">=0.150.0" },
      },
    ]);
    expect(await screen.findByText("codex >=0.150.0")).toBeVisible();
    expect(screen.getByText(i18n.t("platform:runtimes.anyAgent"))).toBeVisible();
  });
});

describe("RuntimesPage features", () => {
  it("shows declared features read-only in the list", async () => {
    setup();
    expect(await screen.findByText(label("trusted_issuer"))).toBeVisible();
    expect(screen.getByText(label("acp_qwen_code"))).toBeVisible();
    expect(screen.queryByText(label("mcp_assertion"))).toBeNull();
    // 列表中没有修改能力的控件。
    expect(screen.queryByRole("checkbox")).toBeNull();
  });

  it("submits the selected features in enum order", async () => {
    setup([]);
    const create = vi.spyOn(api.runtimes, "create").mockResolvedValue(RUNTIME);
    const dialog = within(await openAddDialog());

    await userEvent.type(dialog.getByLabelText(i18n.t("platform:runtimes.version")), "0.5.0");
    await userEvent.type(dialog.getByLabelText(i18n.t("platform:runtimes.t3")), "0.0.47");
    await userEvent.type(
      dialog.getByLabelText(i18n.t("platform:runtimes.image")),
      `registry.example.com/opengent/runtime@sha256:${"b".repeat(64)}`,
    );
    await userEvent.click(dialog.getByRole("checkbox", { name: label("ide_code_server") }));
    await userEvent.click(dialog.getByRole("checkbox", { name: label("acp_qwen_code") }));
    await userEvent.click(dialog.getByRole("checkbox", { name: label("trusted_issuer") }));
    await userEvent.click(dialog.getByRole("button", { name: i18n.t("common:actions.add") }));

    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]?.body).toMatchObject({
      version: "0.5.0",
      t3_version: "0.0.47",
      features: ["trusted_issuer", "acp:qwen-code", "ide:code-server"],
    });
  });

  it("warns, without blocking, when mcp_assertion lacks trusted_issuer", async () => {
    setup([]);
    const dialog = within(await openAddDialog());
    const hint = i18n.t("platform:runtimes.features.mcpNeedsTrustedIssuer");

    expect(dialog.queryByText(hint)).toBeNull();
    await userEvent.click(dialog.getByRole("checkbox", { name: label("mcp_assertion") }));
    expect(dialog.getByText(hint)).toBeVisible();
    await userEvent.click(dialog.getByRole("checkbox", { name: label("trusted_issuer") }));
    expect(dialog.queryByText(hint)).toBeNull();
  });

  it("opens the override confirmation directly when setting an unverified runtime as default", async () => {
    const unverified: Runtime = {
      ...RUNTIME,
      id: "rtv_unverified",
      version: "0.6.0",
      is_default: false,
      latest_verification: undefined,
    };
    setup([unverified]);
    const setDefault = vi.spyOn(api.runtimes, "setDefault").mockResolvedValue({
      ...unverified,
      is_default: true,
    });
    const user = userEvent.setup();
    await user.click(
      await screen.findByRole("button", {
        name: i18n.t("platform:actionsFor", { name: "0.6.0" }),
      }),
    );
    await user.click(
      await screen.findByRole("menuitem", { name: i18n.t("platform:runtimes.setDefault") }),
    );
    expect(setDefault).not.toHaveBeenCalled();
    expect(await screen.findByText(i18n.t("platform:verification.gateHelp"))).toBeVisible();
  });
});
