import type { components } from "@opengent/sdk";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it } from "vite-plus/test";

import {
  emptySandboxInput,
  sandboxBody,
  sandboxInputValid,
  SandboxTargetFields,
} from "~/features/machines/components/SandboxTargetFields";
import { i18n } from "~/i18n";

type Driver = components["schemas"]["SandboxDriver"];

const caps = (hibernate: "pause" | "stop"): Driver["capabilities"] => ({
  persistence: hibernate === "stop" ? "snapshot" : "pause",
  hibernate,
  egress: "tunnel",
  hosting: "saas",
  user_isolation: true,
  custom_image: false,
  max_run_seconds: 0,
});

const vercel = {
  ...emptySandboxInput,
  driver: "vercel" as const,
  hosting: "saas" as const,
  endpoint: "https://api.vercel.com",
  region: "iad1",
  dataProcessor: "Vercel Inc.",
  acknowledged: true,
};

it("requires and sends the Vercel team and project options (M7-1)", () => {
  expect(sandboxInputValid(vercel)).toBe(false);
  const ok = { ...vercel, teamId: "team_abc", projectId: "prj_def" };
  expect(sandboxInputValid(ok)).toBe(true);
  expect(sandboxInputValid({ ...ok, endpoint: "http://10.0.0.5:3000" })).toBe(false);
  expect(sandboxInputValid({ ...ok, teamId: "team abc" })).toBe(false);
  expect(sandboxBody(ok).options).toEqual({ team_id: "team_abc", project_id: "prj_def" });
});

it("applies the request length limits (endpoint 500, region 100, data processor 200)", () => {
  const ok = { ...vercel, teamId: "team_abc", projectId: "prj_def" };
  const long = (n: number) => `https://api.vercel.com/${"a".repeat(n - 23)}`;
  expect(long(500)).toHaveLength(500);
  expect(sandboxInputValid({ ...ok, endpoint: long(500) })).toBe(true);
  expect(sandboxInputValid({ ...ok, endpoint: long(501) })).toBe(false);
  expect(sandboxInputValid({ ...ok, region: "r".repeat(100) })).toBe(true);
  expect(sandboxInputValid({ ...ok, region: "r".repeat(101) })).toBe(false);
  expect(sandboxInputValid({ ...ok, dataProcessor: "p".repeat(200) })).toBe(true);
  expect(sandboxInputValid({ ...ok, dataProcessor: "p".repeat(201) })).toBe(false);
});

it("sends the optional Daytona region and no options for existing drivers", () => {
  const daytona = { ...vercel, driver: "daytona" as const, endpoint: "https://app.daytona.io/api" };
  expect(sandboxInputValid(daytona)).toBe(true);
  expect(sandboxBody(daytona).options).toBeUndefined();
  expect(sandboxBody({ ...daytona, platformRegion: "eu" }).options).toEqual({ region: "eu" });
  const osb = {
    ...emptySandboxInput,
    driver: "opensandbox" as const,
    endpoint: "http://10.0.0.5:8090",
    teamId: "ignored",
  };
  expect(sandboxBody(osb).options).toBeUndefined();
});

it("sends the optional E2B session limit and explains the default by hosting (item 136)", async () => {
  const user = userEvent.setup();
  const e2b = {
    ...emptySandboxInput,
    driver: "e2b" as const,
    endpoint: "http://10.0.0.5:3000",
    sandboxUrl: "http://10.0.0.5:3002",
  };
  expect(sandboxInputValid(e2b)).toBe(true);
  expect(sandboxBody(e2b).options).toBeUndefined();
  for (const v of ["0", "6h", "90m", "1h30m"]) {
    expect(sandboxInputValid({ ...e2b, sessionCap: v })).toBe(true);
  }
  expect(sandboxBody({ ...e2b, sessionCap: "6h" }).options).toEqual({ session_cap: "6h" });
  for (const v of ["6", "1d", "-1h", "abc"]) {
    expect(sandboxInputValid({ ...e2b, sessionCap: v })).toBe(false);
  }
  const drivers: Driver[] = [
    {
      driver: "e2b",
      hosting: ["self-hosted", "saas"],
      capabilities: caps("pause"),
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
      egress_modes: ["tunnel"],
    },
  ];
  const { rerender } = render(
    <SandboxTargetFields drivers={drivers} relayAvailable value={e2b} onChange={() => {}} />,
  );
  const sessionCapInput = screen.getByLabelText(i18n.t("machines:sandbox.options.session_cap"));
  expect(sessionCapInput).toBeVisible();
  const sessionCapField = sessionCapInput.closest('[data-slot="field"]') as HTMLElement;
  await user.click(
    within(sessionCapField).getByRole("button", { name: i18n.t("common:actions.helpTip") }),
  );
  expect(
    await screen.findByText(i18n.t("machines:sandbox.options.sessionCapHelp.selfHosted")),
  ).toBeVisible();
  rerender(
    <SandboxTargetFields
      drivers={drivers}
      relayAvailable
      value={{ ...e2b, hosting: "saas", sessionCap: "1d" }}
      onChange={() => {}}
    />,
  );
  expect(
    await screen.findByText(i18n.t("machines:sandbox.options.sessionCapHelp.saas")),
  ).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.options.sessionCapInvalid"))).toBeVisible();
  expect(screen.queryByLabelText(i18n.t("machines:sandbox.sandboxUrl"))).toBeNull();
});

it("prefills E2B Cloud defaults when switching hosting to saas", async () => {
  const user = userEvent.setup();
  let state: Parameters<typeof SandboxTargetFields>[0]["value"] = {
    ...emptySandboxInput,
    driver: "e2b",
    hosting: "self-hosted",
  };
  const drivers: Driver[] = [
    {
      driver: "e2b",
      hosting: ["self-hosted", "saas"],
      capabilities: caps("pause"),
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
      egress_modes: ["tunnel"],
    },
  ];
  render(
    <SandboxTargetFields
      drivers={drivers}
      relayAvailable={false}
      value={state}
      onChange={(next) => {
        state = next;
      }}
    />,
  );
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.hostings.saas") }));
  expect(state.hosting).toBe("saas");
  expect(state.endpoint).toBe("https://api.e2b.app");
  expect(state.dataProcessor).toBe("E2B");
  expect(state.region).toBe("us-east");
  expect(state.sandboxUrl).toBe("");
});

it("labels drivers that hibernate by stopping and shows their limits", () => {
  const drivers: Driver[] = [
    {
      driver: "vercel",
      hosting: ["saas"],
      capabilities: caps("stop"),
      limits: { max_cpu_millis: 8000, max_memory_bytes: 16 * 2 ** 30, max_disk_bytes: 0 },
      egress_modes: ["tunnel"],
    },
    {
      driver: "e2b",
      hosting: ["self-hosted"],
      capabilities: caps("pause"),
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
      egress_modes: ["tunnel", "platform"],
    },
  ];
  const { rerender } = render(
    <SandboxTargetFields drivers={drivers} relayAvailable value={vercel} onChange={() => {}} />,
  );
  expect(screen.getByText(i18n.t("machines:sandbox.hibernateStopHelp"))).toBeVisible();
  expect(
    screen.getByText(i18n.t("machines:sandbox.driverLimits", { limits: "8 vCPU · 16 GiB" })),
  ).toBeVisible();
  expect(screen.getByLabelText(i18n.t("machines:sandbox.options.team_id"))).toBeVisible();
  rerender(
    <SandboxTargetFields
      drivers={drivers}
      relayAvailable
      value={{ ...emptySandboxInput, driver: "e2b" }}
      onChange={() => {}}
    />,
  );
  expect(screen.queryByText(i18n.t("machines:sandbox.hibernateStopHelp"))).toBeNull();
  expect(screen.queryByLabelText(i18n.t("machines:sandbox.options.team_id"))).toBeNull();
});

it("fills the Daytona endpoint and data processor and lists its requirements (M7-3)", async () => {
  const user = userEvent.setup();
  const daytonaDriver: Driver = {
    driver: "daytona",
    hosting: ["saas"],
    egress_modes: ["tunnel"],
    capabilities: { ...caps("stop"), persistence: "disk" },
    limits: { max_cpu_millis: 4000, max_memory_bytes: 8 * 2 ** 30, max_disk_bytes: 10 * 2 ** 30 },
  };
  let value = emptySandboxInput;
  const { rerender } = render(
    <SandboxTargetFields
      drivers={[daytonaDriver]}
      relayAvailable={false}
      value={value}
      onChange={(v) => (value = v)}
    />,
  );
  await user.click(
    screen.getByRole("button", { name: i18n.t("machines:sandbox.drivers.daytona") }),
  );
  expect(value).toMatchObject({
    driver: "daytona",
    hosting: "saas",
    endpoint: "https://app.daytona.io/api",
    dataProcessor: "Daytona Platforms Inc.",
  });
  rerender(
    <SandboxTargetFields
      drivers={[daytonaDriver]}
      relayAvailable={false}
      value={value}
      onChange={() => {}}
    />,
  );
  const daytonaRegionField = screen
    .getByLabelText(i18n.t("machines:sandbox.options.region"))
    .closest('[data-slot="field"]') as HTMLElement;
  await user.click(
    within(daytonaRegionField).getByRole("button", { name: i18n.t("common:actions.helpTip") }),
  );
  expect(
    await screen.findByText(i18n.t("machines:sandbox.options.daytonaRequirements")),
  ).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.hibernateStopHelp"))).toBeVisible();
  expect(
    screen.getByText(
      i18n.t("machines:sandbox.driverLimits", { limits: "4 vCPU · 8 GiB · 10 GiB" }),
    ),
  ).toBeVisible();
  expect(sandboxInputValid({ ...value, region: "us", acknowledged: true })).toBe(true);
});

it("clears the Daytona default endpoint when switching to another driver, while keeping custom URLs", async () => {
  const user = userEvent.setup();
  const drivers: Driver[] = [
    {
      driver: "daytona",
      hosting: ["saas"],
      egress_modes: ["tunnel"],
      capabilities: { ...caps("stop"), persistence: "disk" },
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
    },
    {
      driver: "e2b",
      hosting: ["self-hosted", "saas"],
      egress_modes: ["tunnel"],
      capabilities: caps("pause"),
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
    },
  ];
  let value = emptySandboxInput;
  const { rerender } = render(
    <SandboxTargetFields
      drivers={drivers}
      relayAvailable={false}
      value={value}
      onChange={(v) => (value = v)}
    />,
  );
  await user.click(
    screen.getByRole("button", { name: i18n.t("machines:sandbox.drivers.daytona") }),
  );
  expect(value.endpoint).toBe("https://app.daytona.io/api");
  rerender(
    <SandboxTargetFields
      drivers={drivers}
      relayAvailable={false}
      value={value}
      onChange={(v) => (value = v)}
    />,
  );
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.drivers.e2b") }));
  expect(value.driver).toBe("e2b");
  expect(value.endpoint).toBe("");
  expect(value.dataProcessor).toBe("");

  const custom = { ...value, endpoint: "http://10.0.0.5:3000" };
  rerender(
    <SandboxTargetFields
      drivers={drivers}
      relayAvailable={false}
      value={custom}
      onChange={(v) => (value = v)}
    />,
  );
  await user.click(
    screen.getByRole("button", { name: i18n.t("machines:sandbox.drivers.daytona") }),
  );
  expect(value.endpoint).toBe("http://10.0.0.5:3000");
});
