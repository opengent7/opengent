import type { components } from "@opengent/sdk";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { expect, it } from "vite-plus/test";

import {
  emptySandboxInput,
  flattenSandboxOptions,
  sandboxAdvancedHasErrors,
  SandboxAdvancedFields,
  sandboxBody,
  sandboxInputValid,
  SandboxTargetFields,
  secureOrPrivate,
  sessionCapValid,
  suggestSandboxName,
  type SandboxInput,
} from "~/features/machines/components/SandboxTargetFields";
import { i18n } from "~/i18n";

type Driver = components["schemas"]["SandboxDriver"];

const caps = (hibernate: "pause" | "stop"): Driver["capabilities"] => ({
  persistence: hibernate === "stop" ? "snapshot" : "pause",
  hibernate,
  egress: "tunnel",
  hosting: "saas",
  user_isolation: true,
  custom_image: true,
  max_run_seconds: 0,
});

const vercel: SandboxInput = {
  ...emptySandboxInput,
  driver: "vercel",
  hosting: "saas",
  endpoint: "https://api.vercel.com",
  region: "iad1",
  dataProcessor: "Vercel Inc.",
  acknowledged: true,
};

function StatefulSandboxFields({ drivers, initial }: { drivers: Driver[]; initial: SandboxInput }) {
  const [value, setValue] = useState(initial);
  const [apiKey, setApiKey] = useState("");
  return (
    <SandboxTargetFields
      drivers={drivers}
      value={value}
      apiKey={apiKey}
      onChange={setValue}
      onApiKeyChange={setApiKey}
    />
  );
}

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
  const daytona: SandboxInput = {
    ...vercel,
    driver: "daytona",
    endpoint: "https://app.daytona.io/api",
  };
  expect(sandboxInputValid(daytona)).toBe(true);
  expect(sandboxBody(daytona).options).toBeUndefined();
  expect(sandboxBody({ ...daytona, platformRegion: "eu" }).options).toEqual({ region: "eu" });
  const osb: SandboxInput = {
    ...emptySandboxInput,
    driver: "opensandbox",
    endpoint: "http://10.0.0.5:8090",
    teamId: "ignored",
  };
  expect(sandboxBody(osb).options).toBeUndefined();
});

it("flattens (driver, hosting) into one-click choices and drops empty-hosting drivers", () => {
  const drivers: Driver[] = [
    {
      driver: "vercel",
      hosting: [],
      capabilities: caps("stop"),
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
      egress_modes: ["tunnel"],
    },
    {
      driver: "e2b",
      hosting: ["self-hosted", "saas"],
      capabilities: caps("pause"),
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
      egress_modes: ["tunnel"],
    },
  ];
  const opts = flattenSandboxOptions(drivers);
  expect(opts.map((o) => o.key)).toEqual(["e2b:saas", "e2b:self-hosted"]);
});

it("deduplicates suggested target names case-insensitively", () => {
  expect(suggestSandboxName("e2b", "saas", [])).toBe("e2b-cloud");
  expect(suggestSandboxName("e2b", "self-hosted", ["E2B", "e2b-2"])).toBe("e2b-3");
  expect(suggestSandboxName("cubesandbox", "self-hosted", ["cubesandbox"])).toBe("cubesandbox-2");
});

it("keeps session cap and relay options in SandboxAdvancedFields and explains defaults by hosting", async () => {
  const user = userEvent.setup();
  const e2b: SandboxInput = {
    ...emptySandboxInput,
    driver: "e2b",
    endpoint: "http://10.0.0.5:3000",
    sandboxUrl: "http://10.0.0.5:3002",
  };
  expect(sandboxInputValid(e2b)).toBe(true);
  expect(sandboxBody(e2b).options).toBeUndefined();
  for (const v of ["0", "6h", "90m", "1h30m"]) {
    expect(sandboxInputValid({ ...e2b, sessionCap: v })).toBe(true);
  }
  expect(sandboxBody({ ...e2b, sessionCap: "6h" }).options).toEqual({ session_cap: "6h" });
  for (const v of ["6", "1d", "-1h", "abc", "721h", "720h1m"]) {
    expect(sandboxInputValid({ ...e2b, sessionCap: v })).toBe(false);
    expect(sessionCapValid(v)).toBe(false);
    expect(sandboxAdvancedHasErrors({ ...e2b, sessionCap: v })).toBe(true);
  }
  expect(sessionCapValid("720h")).toBe(true);
  expect(secureOrPrivate("http://[fd00::1]:3000")).toBe(true);
  expect(secureOrPrivate("http://[::1]:3000")).toBe(true);
  expect(
    sandboxInputValid({
      ...e2b,
      endpoint: "http://[fd00::1]:3000",
      sandboxUrl: "http://[fd00::1]:3002",
    }),
  ).toBe(true);
  expect(sandboxInputValid({ ...e2b, endpoint: "http://10.0.0.5:3000?api_key=leak" })).toBe(false);
  expect(sandboxInputValid({ ...e2b, endpoint: "http://10.0.0.5:3000#frag" })).toBe(false);
  expect(sandboxInputValid({ ...e2b, sandboxUrl: "http://10.0.0.5:3002?tok=leak" })).toBe(false);

  const { rerender } = render(
    <SandboxAdvancedFields value={e2b} relayAvailable={false} onChange={() => {}} />,
  );
  // 未配置公网中继时不展示平台入口选择器
  expect(screen.queryByText(i18n.t("machines:sandbox.platformEntry"))).toBeNull();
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
    <SandboxAdvancedFields
      value={{ ...e2b, hosting: "saas", sessionCap: "1d" }}
      relayAvailable
      relaySelectable
      onChange={() => {}}
    />,
  );
  expect(screen.getByText(i18n.t("machines:sandbox.platformEntry"))).toBeVisible();
  expect(
    await screen.findByText(i18n.t("machines:sandbox.options.sessionCapHelp.saas")),
  ).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.options.sessionCapInvalid"))).toBeVisible();
});

it("prefills E2B Cloud defaults and renders a single-line editable compliance acknowledgement", async () => {
  const user = userEvent.setup();
  const drivers: Driver[] = [
    {
      driver: "e2b",
      hosting: ["self-hosted", "saas"],
      capabilities: caps("pause"),
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
      egress_modes: ["tunnel"],
    },
  ];
  render(<StatefulSandboxFields drivers={drivers} initial={emptySandboxInput} />);

  await user.click(
    screen.getByRole("button", { name: i18n.t("machines:sandbox.platformChoices.e2b_saas") }),
  );
  // 首屏无需再填 API 地址，直接输入 API Key + 勾选单行合规确认
  expect(screen.queryByLabelText(i18n.t("machines:sandbox.endpoint"))).toBeNull();
  expect(screen.getByLabelText(i18n.t("machines:sandbox.apiKey"))).toBeVisible();
  const ack = screen.getByRole("checkbox");
  expect(ack).not.toBeChecked();
  expect(
    screen.getByText(
      i18n.t("machines:sandbox.saasAckSummary", { processor: "E2B", region: "us-east" }),
    ),
  ).toBeVisible();
  await user.click(ack);
  expect(ack).toBeChecked();

  // 点击“修改”并修改地域后应自动取消勾选，要求重新确认
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.saasAckEdit") }));
  const region = screen.getByLabelText(/数据驻留地域|Data residency region/);
  await user.clear(region);
  await user.type(region, "eu-central");
  expect(screen.getByRole("checkbox")).not.toBeChecked();
});

it("auto-syncs CubeSandbox simple-origin traffic URL and suggests ports for E2B Embed & SPACE", async () => {
  const user = userEvent.setup();
  const drivers: Driver[] = [
    {
      driver: "cubesandbox",
      hosting: ["self-hosted"],
      egress_modes: ["tunnel"],
      capabilities: caps("pause"),
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
    },
    {
      driver: "e2b",
      hosting: ["self-hosted"],
      egress_modes: ["tunnel"],
      capabilities: caps("pause"),
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
    },
    {
      driver: "space",
      hosting: ["self-hosted"],
      egress_modes: ["tunnel"],
      capabilities: { ...caps("pause"), custom_image: false },
      limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
    },
  ];
  let latest: SandboxInput = emptySandboxInput;
  function Harness() {
    const [val, setVal] = useState(emptySandboxInput);
    const [key, setKey] = useState("");
    return (
      <SandboxTargetFields
        drivers={drivers}
        value={val}
        apiKey={key}
        onChange={(next) => {
          latest = next;
          setVal(next);
        }}
        onApiKeyChange={setKey}
      />
    );
  }
  render(<Harness />);

  // CubeSandbox 单入口默认隐藏重复的流量地址输入框并自动同步提交同一地址
  await user.click(
    screen.getByRole("button", {
      name: i18n.t("machines:sandbox.platformChoices.cubesandbox_self_hosted"),
    }),
  );
  await user.type(screen.getByLabelText(i18n.t("machines:sandbox.endpoint")), "http://10.0.0.5:80");
  expect(latest.sandboxUrl).toBe("http://10.0.0.5:80");
  expect(screen.getByText(i18n.t("machines:sandbox.sandboxUrlSameAsApi"))).toBeVisible();
  expect(screen.queryByLabelText(i18n.t("machines:sandbox.sandboxUrl"))).toBeNull();

  // 点击“修改”后可展开独立流量地址
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.sandboxUrlEdit") }));
  expect(screen.getByLabelText(i18n.t("machines:sandbox.sandboxUrl"))).toHaveValue(
    "http://10.0.0.5:80",
  );

  // E2B 自托管输入 :3000 自动建议 :3002
  await user.click(
    screen.getByRole("button", {
      name: i18n.t("machines:sandbox.platformChoices.e2b_self_hosted"),
    }),
  );
  await user.type(
    screen.getByLabelText(i18n.t("machines:sandbox.endpoint")),
    "http://10.0.0.5:3000",
  );
  expect(screen.getByLabelText(i18n.t("machines:sandbox.sandboxUrl"))).toHaveValue(
    "http://10.0.0.5:3002",
  );

  // Perplexity SPACE 输入 :8080 自动建议 :8090 并展示前置说明
  await user.click(
    screen.getByRole("button", {
      name: i18n.t("machines:sandbox.platformChoices.space_self_hosted"),
    }),
  );
  expect(screen.getByText(i18n.t("machines:sandbox.spaceRequirements"))).toBeVisible();
  await user.type(
    screen.getByLabelText(i18n.t("machines:sandbox.endpoint")),
    "http://10.0.0.5:8080",
  );
  expect(screen.getByLabelText(i18n.t("machines:sandbox.sandboxUrl"))).toHaveValue(
    "http://10.0.0.5:8090",
  );
});

it("fills Daytona defaults and prompts inline for unknown data residency region", async () => {
  const user = userEvent.setup();
  const daytonaDriver: Driver = {
    driver: "daytona",
    hosting: ["saas"],
    egress_modes: ["tunnel"],
    capabilities: { ...caps("stop"), persistence: "disk" },
    limits: { max_cpu_millis: 4000, max_memory_bytes: 8 * 2 ** 30, max_disk_bytes: 10 * 2 ** 30 },
  };
  let latest: SandboxInput = emptySandboxInput;
  function Harness() {
    const [val, setVal] = useState(emptySandboxInput);
    const [key, setKey] = useState("");
    return (
      <>
        <SandboxTargetFields
          drivers={[daytonaDriver]}
          value={val}
          apiKey={key}
          onChange={(next) => {
            latest = next;
            setVal(next);
          }}
          onApiKeyChange={setKey}
        />
        <SandboxAdvancedFields value={val} relayAvailable={false} onChange={setVal} />
      </>
    );
  }
  render(<Harness />);
  await user.click(
    screen.getByRole("button", { name: i18n.t("machines:sandbox.platformChoices.daytona_saas") }),
  );
  expect(latest).toMatchObject({
    driver: "daytona",
    hosting: "saas",
    endpoint: "https://app.daytona.io/api",
    dataProcessor: "Daytona Platforms Inc.",
  });
  // Daytona 没有默认驻留地域，主表单应就地展示数据驻留地域输入框，输入多字符期间不得卸载，确认框在填完后启用
  expect(screen.getByRole("checkbox")).toHaveAttribute("aria-disabled", "true");
  const residency = screen.getByLabelText(/数据驻留地域|Data residency region/);
  await user.type(residency, "us-east-1");
  expect(screen.getByLabelText(/数据驻留地域|Data residency region/)).toHaveValue("us-east-1");
  expect(latest.region).toBe("us-east-1");
  await user.click(screen.getByRole("checkbox"));
  expect(sandboxBody(latest).region).toBe("us-east-1");
  expect(screen.getByRole("checkbox")).not.toHaveAttribute("aria-disabled", "true");

  // 高级选项中保留 Daytona 平台执行区域与要求说明
  const execRegion = screen.getByLabelText(i18n.t("machines:sandbox.options.region"));
  const field = execRegion.closest('[data-slot="field"]') as HTMLElement;
  await user.click(within(field).getByRole("button", { name: i18n.t("common:actions.helpTip") }));
  expect(
    await screen.findByText(i18n.t("machines:sandbox.options.daytonaRequirements")),
  ).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.hibernateStopHelp"))).toBeVisible();
  expect(
    screen.getByText(
      i18n.t("machines:sandbox.driverLimits", { limits: "4 vCPU · 8 GiB · 10 GiB" }),
    ),
  ).toBeVisible();
});
