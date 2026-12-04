import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { EgressModeEditor } from "~/features/machines/components/EgressModeEditor";
import { i18n } from "~/i18n";

type Target = components["schemas"]["Target"];
type EgressTranslation = components["schemas"]["EgressTranslation"];

function wrap(node: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
}

afterEach(() => vi.restoreAllMocks());

// 动态拼接的键不在 i18next 的键类型中：按普通字符串调用。
const translate = i18n.t as unknown as (key: string, opts?: Record<string, unknown>) => string;
const k = (key: string, opts?: Record<string, unknown>) =>
  translate(`machines:sandbox.egressMode.${key}`, opts);

const translation: EgressTranslation = {
  egress_mode: "tunnel",
  supported: true,
  platform_addresses: ["gw.example.com:8443"],
  allow_domains: ["github.com", "registry.npmjs.org"],
  deny_cidrs: [],
  deny_domains: [],
  losses: [
    { code: "port_unreachable", dropped: true, rules: ["git.example.com:22"] },
    { code: "dns_resolver_open", dropped: false, rules: [] },
  ],
  max_rules: 0,
};

it("switches to platform egress after showing the losses and requiring acknowledgement", async () => {
  const get = vi.spyOn(api.targets, "getEgressTranslation").mockResolvedValue(translation);
  const update = vi.spyOn(api.targets, "update").mockResolvedValue({} as Target);
  const user = userEvent.setup();
  wrap(
    <EgressModeEditor
      tenant="acme"
      targetId="tgt_e2b"
      current="tunnel"
      modes={["tunnel", "platform"]}
      pending={0}
    />,
  );
  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.helpTip") }));
  expect(await screen.findByText(k("help.tunnel"))).toBeVisible();
  expect(get).not.toHaveBeenCalled();
  await user.click(screen.getByRole("button", { name: k("modes.platform") }));
  expect(await screen.findByText(k("losses.port_unreachable"))).toBeVisible();
  expect(screen.getByText("git.example.com:22")).toBeVisible();
  expect(screen.getByText(k("losses.dns_resolver_open"))).toBeVisible();
  expect(screen.getByText(k("noBlockRecords.title"))).toBeVisible();
  expect(screen.getByText(k("summary", { domains: 2, platform: 1 }))).toBeVisible();
  const save = screen.getByRole("button", { name: i18n.t("common:actions.save") });
  expect(save).toBeDisabled();
  await user.click(screen.getByRole("checkbox", { name: k("acknowledge") }));
  expect(save).toBeEnabled();
  await user.click(save);
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { target: "tgt_e2b" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { egress_mode: "platform", acknowledge_egress_losses: true },
    }),
  );
});

it("blocks the switch when the policy cannot be applied", async () => {
  vi.spyOn(api.targets, "getEgressTranslation").mockResolvedValue({
    ...translation,
    losses: [],
    error: "egress_policy_too_large",
    max_rules: 10,
  });
  const user = userEvent.setup();
  wrap(
    <EgressModeEditor
      tenant="acme"
      targetId="tgt_e2b"
      current="tunnel"
      modes={["tunnel", "platform"]}
      pending={0}
    />,
  );
  await user.click(screen.getByRole("button", { name: k("modes.platform") }));
  expect(await screen.findByText(k("errors.egress_policy_too_large.title"))).toBeVisible();
  expect(screen.getByText(k("noLosses"))).toBeVisible();
  await user.click(screen.getByRole("checkbox", { name: k("acknowledge") }));
  expect(screen.getByRole("button", { name: i18n.t("common:actions.save") })).toBeDisabled();
});

it("shows the loading and error states of the preview", async () => {
  let reject: (e: unknown) => void = () => {};
  vi.spyOn(api.targets, "getEgressTranslation").mockImplementation(
    () => new Promise((_, r) => (reject = r)),
  );
  const user = userEvent.setup();
  wrap(
    <EgressModeEditor
      tenant="acme"
      targetId="tgt_e2b"
      current="tunnel"
      modes={["tunnel", "platform"]}
      pending={0}
    />,
  );
  await user.click(screen.getByRole("button", { name: k("modes.platform") }));
  expect(screen.getByTestId("egress-translation-loading")).toBeInTheDocument();
  reject(new Error("boom"));
  expect(await screen.findByText(k("previewFailed"))).toBeVisible();
  expect(screen.getByRole("button", { name: i18n.t("common:actions.retry") })).toBeVisible();
});

it("switches back to tunnel without acknowledgement and shows pending instances", async () => {
  vi.spyOn(api.targets, "getEgressTranslation").mockResolvedValue({
    ...translation,
    egress_mode: "platform",
  });
  const update = vi.spyOn(api.targets, "update").mockResolvedValue({} as Target);
  const user = userEvent.setup();
  wrap(
    <EgressModeEditor
      tenant="acme"
      targetId="tgt_e2b"
      current="platform"
      modes={["tunnel", "platform"]}
      pending={2}
    />,
  );
  expect(screen.getByText(k("pending", { count: 2 }))).toBeVisible();
  expect(await screen.findByText(k("losses.port_unreachable"))).toBeVisible();
  await user.click(screen.getByRole("button", { name: k("modes.tunnel") }));
  expect(screen.getByText(k("effect.tunnel"))).toBeVisible();
  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { target: "tgt_e2b" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { egress_mode: "tunnel" },
    }),
  );
});

it("disables platform egress for drivers without native policies", () => {
  wrap(
    <EgressModeEditor
      tenant="acme"
      targetId="tgt_osb"
      current="tunnel"
      modes={["tunnel"]}
      pending={0}
    />,
  );
  expect(screen.getByRole("button", { name: k("modes.platform") })).toBeDisabled();
  expect(screen.getByText(k("unsupported"))).toBeVisible();
});
