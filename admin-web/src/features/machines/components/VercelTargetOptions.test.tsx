import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { expect, it, vi } from "vite-plus/test";

import { SandboxCheckResult } from "~/features/machines/components/SandboxCredentialForm";
import { SandboxTargetCard } from "~/features/machines/components/SandboxTargetCard";
import {
  emptySandboxInput,
  SandboxAdvancedFields,
  sandboxBody,
  sandboxInputValid,
  SandboxTargetFields,
} from "~/features/machines/components/SandboxTargetFields";
import {
  vercelDefaultEndpoint,
  vercelOptions,
  vercelOptionsValid,
} from "~/features/machines/components/VercelTargetOptions";
import { i18n } from "~/i18n";

type Driver = components["schemas"]["SandboxDriver"];
type Target = components["schemas"]["Target"];

const vercelDriver: Driver = {
  driver: "vercel",
  hosting: ["saas"],
  capabilities: {
    persistence: "snapshot",
    hibernate: "stop",
    egress: "tunnel",
    hosting: "saas",
    user_isolation: true,
    custom_image: false,
    max_run_seconds: 86400,
  },
  limits: { max_cpu_millis: 32000, max_memory_bytes: 64 * 2 ** 30, max_disk_bytes: 64 * 2 ** 30 },
  egress_modes: ["tunnel"],
};

const input = {
  ...emptySandboxInput,
  driver: "vercel" as const,
  hosting: "saas" as const,
  endpoint: vercelDefaultEndpoint,
  region: "US East",
  dataProcessor: "Vercel Inc.",
  acknowledged: true,
  teamId: "team_abc",
  projectId: "prj_def",
};

it("validates and sends the Vercel options with the optional region (M7-4)", () => {
  expect(vercelOptionsValid(input)).toBe(true);
  expect(vercelOptions(input)).toEqual({ team_id: "team_abc", project_id: "prj_def" });
  expect(sandboxBody({ ...input, platformRegion: "fra1" }).options).toEqual({
    team_id: "team_abc",
    project_id: "prj_def",
    region: "fra1",
  });
  expect(sandboxInputValid({ ...input, platformRegion: "fra 1" })).toBe(false);
  expect(sandboxInputValid({ ...input, projectId: "" })).toBe(false);
  expect(sandboxInputValid(input)).toBe(true);
});

it("fills the Vercel API URL and data processor when the driver is picked", async () => {
  const onChange = vi.fn();
  render(
    <SandboxTargetFields
      drivers={[vercelDriver]}
      value={emptySandboxInput}
      apiKey=""
      onChange={onChange}
      onApiKeyChange={() => {}}
    />,
  );
  await userEvent.click(
    screen.getByRole("button", { name: i18n.t("machines:sandbox.platformChoices.vercel_saas") }),
  );
  expect(onChange).toHaveBeenCalledWith(
    expect.objectContaining({
      driver: "vercel",
      hosting: "saas",
      endpoint: vercelDefaultEndpoint,
      dataProcessor: "Vercel Inc.",
    }),
  );
});

it("shows the Vercel requirements, team, project and advanced region fields", async () => {
  const user = userEvent.setup();
  render(
    <>
      <SandboxTargetFields
        drivers={[vercelDriver]}
        value={input}
        apiKey=""
        onChange={() => {}}
        onApiKeyChange={() => {}}
      />
      <SandboxAdvancedFields value={input} relayAvailable={false} onChange={() => {}} />
    </>,
  );
  expect(screen.getByText(i18n.t("machines:sandbox.vercel.requirements"))).toBeVisible();
  expect(screen.getByLabelText(i18n.t("machines:sandbox.options.team_id"))).toHaveValue("team_abc");
  expect(screen.getByLabelText(i18n.t("machines:sandbox.options.project_id"))).toHaveValue(
    "prj_def",
  );
  const regionInput = screen.getByLabelText(i18n.t("machines:sandbox.options.region"));
  expect(regionInput).toHaveAttribute("placeholder", "iad1");
  const regionField = regionInput.closest('[data-slot="field"]') as HTMLElement;
  await user.click(
    within(regionField).getByRole("button", { name: i18n.t("common:actions.helpTip") }),
  );
  expect(await screen.findByText(i18n.t("machines:sandbox.vercel.regionHelp"))).toBeVisible();
});

it("explains Vercel check failures and warnings by their codes", () => {
  const { unmount } = render(
    <SandboxCheckResult
      check={{
        ok: false,
        reachable: true,
        authorized: true,
        checked_at: "2026-10-24T08:00:00Z",
        error: "vercel_plan_hobby: Vercel Hobby teams are not supported",
      }}
    />,
  );
  expect(screen.getByText(i18n.t("machines:sandbox.checkReasons.vercel_plan_hobby"))).toBeVisible();
  unmount();
  render(
    <SandboxCheckResult
      check={{
        ok: true,
        reachable: true,
        authorized: true,
        checked_at: "2026-10-24T08:00:00Z",
        warnings: ["vercel_plan_unknown", "vercel_token_no_expiry", "vercel_platform_ip"],
      }}
    />,
  );
  for (const w of [
    "vercel_plan_unknown",
    "vercel_token_no_expiry",
    "vercel_platform_ip",
  ] as const) {
    expect(screen.getByText(i18n.t(`machines:sandbox.checkWarnings.${w}.title`))).toBeVisible();
  }
});

function wrap(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
}

it("labels the VCR image sync record instead of template resources", () => {
  const target = {
    id: "tgt_vercel",
    name: "vercel",
    type: "sandbox",
    access_mode: "agent",
    visibility: "tenant",
    project_ids: [],
    min_sandbox_level: "standard",
    labels: {},
    status: "ready",
    nodes_total: 0,
    nodes_ready: 0,
    pool: false,
    created_at: "2026-10-24T00:00:00Z",
    sandbox: {
      driver: "vercel",
      hosting: "saas",
      endpoint: vercelDefaultEndpoint,
      region: "US East",
      data_processor: "Vercel Inc.",
      max_concurrency: 5,
      running_instances: 0,
      key_last4: "abcd",
      egress_policy: "sandbox",
      platform_entry: "direct",
      relay_available: false,
      instances_on_other_entry: 0,
      platform_entry_migration: "keep_until_rebuild",
      settings: { strict_account_checks: false, custom_images: true },
      driver_offered: true,
      platform_entry_editable: true,
      relay_selectable: false,
      options: { team_id: "team_abc", project_id: "prj_def", region: "fra1" },
      egress_mode: "tunnel",
      egress_modes: ["tunnel"],
      egress_pending: 0,
      capabilities: vercelDriver.capabilities,
      limits: {
        max_cpu_millis: 8000,
        max_memory_bytes: 16 * 2 ** 30,
        max_disk_bytes: 64 * 2 ** 30,
      },
      templates: [
        {
          name: "opengent-runtime:rt-0123456789ab",
          image: "registry.example.com/opengent/runtime@sha256:0123",
          cpu_count: 0,
          memory_mb: 0,
          status: "ready",
          error: "",
          updated_at: "2026-10-24T08:00:00Z",
        },
      ],
    },
  } as Target;
  wrap(<SandboxTargetCard tenant="acme" target={target} />);
  expect(screen.getByText(i18n.t("machines:sandbox.imageSync"))).toBeVisible();
  expect(screen.getByText("fra1")).toBeVisible();
});
