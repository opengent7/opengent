import type { components } from "@opengent/sdk";
import { render, screen } from "@testing-library/react";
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
  expect(screen.getByText(i18n.t("machines:sandbox.options.daytonaRequirements"))).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.hibernateStopHelp"))).toBeVisible();
  expect(
    screen.getByText(
      i18n.t("machines:sandbox.driverLimits", { limits: "4 vCPU · 8 GiB · 10 GiB" }),
    ),
  ).toBeVisible();
  expect(sandboxInputValid({ ...value, region: "us", acknowledged: true })).toBe(true);
});
