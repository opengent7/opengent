import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import { DesktopReleasesSection } from "~/features/desktop-releases/components/DesktopReleasesSection";
import { i18n } from "~/i18n";

type Policy = components["schemas"]["DesktopChannelPolicy"];

afterEach(() => vi.restoreAllMocks());

function setup(runtimes: components["schemas"]["RuntimeVersion"][] = []) {
  vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: runtimes });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <DesktopReleasesSection />
    </QueryClientProvider>,
  );
}

it("shows the release list and saves or clears each channel independently", async () => {
  let policies: Policy[] = ["stable", "beta"].map((channel) => ({
    channel: channel as Policy["channel"],
    recommended_version: "",
    minimum_version: "",
    update_url: `/downloads/desktop/${channel}/`,
  }));
  vi.spyOn(api.desktopReleases, "list").mockResolvedValue({
    items: [
      {
        id: "drl_test",
        version: "1.2.0",
        channel: "stable",
        platform: "mac",
        arch: "arm64",
        staging_percentage: 25,
        files: [],
        sha256: "a".repeat(64),
        created_by: "usr_super",
        created_at: "2026-10-15T08:00:00Z",
        updated_at: "2026-10-15T08:00:00Z",
      },
    ],
  });
  vi.spyOn(api.desktopReleases, "getPolicy").mockImplementation(async () => ({ items: policies }));
  const update = vi.spyOn(api.desktopReleases, "updatePolicy").mockImplementation(async (args) => {
    const policy = { ...policies.find((p) => p.channel === args.path.channel)!, ...args.body };
    policies = policies.map((p) => (p.channel === policy.channel ? policy : p));
    return policy;
  });
  const user = userEvent.setup();
  setup();
  expect(
    await screen.findByRole("row", { name: /1.2.0.*稳定通道.*macOS.*arm64.*25%/ }),
  ).toBeVisible();
  const stable = within(await screen.findByRole("form", { name: "稳定通道更新策略" }));
  const beta = within(screen.getByRole("form", { name: "Beta 通道更新策略" }));
  expect(stable.getByLabelText("推荐版本")).toHaveAttribute("list", "desktop-stable-versions");
  const stableList = document.getElementById("desktop-stable-versions");
  expect(stableList?.querySelectorAll("option")).toHaveLength(1);
  expect(stableList?.querySelector("option")?.getAttribute("value")).toBe("1.2.0");
  expect(beta.getByLabelText("推荐版本")).not.toHaveAttribute("list");
  await fillInput(user, stable.getByLabelText("推荐版本"), "1.2.0");
  await fillInput(user, stable.getByLabelText("最低版本"), "1.0.0");
  await user.click(stable.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { channel: "stable" },
      body: { recommended_version: "1.2.0", minimum_version: "1.0.0" },
    }),
  );
  await waitFor(() =>
    expect(screen.getByLabelText("最低版本", { selector: "#desktop-stable-minimum" })).toHaveValue(
      "1.0.0",
    ),
  );
  await user.clear(screen.getByLabelText("最低版本", { selector: "#desktop-stable-minimum" }));
  await user.click(
    within(screen.getByRole("form", { name: "稳定通道更新策略" })).getByRole("button", {
      name: "保存",
    }),
  );
  await waitFor(() =>
    expect(policies.find((p) => p.channel === "stable")?.minimum_version).toBe(""),
  );
  expect(beta.getByLabelText("推荐版本")).toHaveValue("");
  await fillInput(user, beta.getByLabelText("推荐版本"), "1.3.0-beta.1");
  await user.click(beta.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(policies.find((p) => p.channel === "beta")?.recommended_version).toBe("1.3.0-beta.1"),
  );
});

it("shows an empty state and registers a new desktop release", async () => {
  vi.spyOn(api.desktopReleases, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.desktopReleases, "getPolicy").mockResolvedValue({ items: [] });
  const createSpy = vi
    .spyOn(api.desktopReleases, "create")
    .mockResolvedValue({ id: "drl_new" } as never);
  const user = userEvent.setup();
  setup();
  expect(await screen.findByText("暂无桌面端版本")).toBeVisible();

  await user.click(screen.getByRole("button", { name: "登记版本" }));
  const dialog = await screen.findByRole("dialog");
  await fillInput(user, within(dialog).getByLabelText("版本"), "1.4.0");
  await user.clear(within(dialog).getByLabelText("架构"));
  await fillInput(user, within(dialog).getByLabelText("架构"), "aarch64");
  await fillInput(user, within(dialog).getByLabelText("主安装包 SHA-256"), "b".repeat(64));
  await fillInput(user, within(dialog).getByLabelText("文件名"), "OpenGent-1.4.0-arm64.dmg");
  await fillInput(user, within(dialog).getByLabelText("文件大小（字节）"), "204800");
  const validSha512 = `${"A".repeat(86)}==`;
  await fillInput(user, within(dialog).getByLabelText("SHA-512（Base64）"), validSha512);
  await user.click(within(dialog).getByRole("button", { name: "登记版本" }));

  await waitFor(() =>
    expect(createSpy).toHaveBeenCalledWith({
      body: {
        version: "1.4.0",
        channel: "stable",
        platform: "mac",
        arch: "aarch64",
        sha256: "b".repeat(64),
        staging_percentage: 100,
        files: [{ name: "OpenGent-1.4.0-arm64.dmg", size: 204800, sha512: validSha512 }],
      },
    }),
  );
});

it("blocks invalid policy SemVer and minimum > recommended with inline errors", async () => {
  vi.spyOn(api.desktopReleases, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.desktopReleases, "getPolicy").mockResolvedValue({
    items: [
      {
        channel: "stable",
        recommended_version: "",
        minimum_version: "",
        update_url: "/downloads/desktop/stable/",
      },
    ],
  });
  const update = vi.spyOn(api.desktopReleases, "updatePolicy");
  const user = userEvent.setup();
  setup();

  const stable = within(await screen.findByRole("form", { name: "稳定通道更新策略" }));
  await fillInput(user, stable.getByLabelText("推荐版本"), "v1.0.0");
  await user.click(stable.getByRole("button", { name: "保存" }));
  expect(await stable.findByText(/不含 v 前缀/)).toBeVisible();
  expect(update).not.toHaveBeenCalled();

  await user.clear(stable.getByLabelText("推荐版本"));
  await fillInput(user, stable.getByLabelText("推荐版本"), "1.0.0");
  await fillInput(user, stable.getByLabelText("最低版本"), "1.1.0");
  await user.click(stable.getByRole("button", { name: "保存" }));
  expect(await stable.findByText("最低版本不能高于推荐版本。")).toBeVisible();
  expect(update).not.toHaveBeenCalled();
});

it("rejects malformed SHA-512 and duplicate filenames in CreateDesktopReleaseDialog", async () => {
  vi.spyOn(api.desktopReleases, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.desktopReleases, "getPolicy").mockResolvedValue({ items: [] });
  const createSpy = vi.spyOn(api.desktopReleases, "create");
  const user = userEvent.setup();
  setup();

  await user.click(await screen.findByRole("button", { name: "登记版本" }));
  const dialog = await screen.findByRole("dialog");
  await fillInput(user, within(dialog).getByLabelText("版本"), "1.5.0");
  await fillInput(user, within(dialog).getByLabelText("主安装包 SHA-256"), "b".repeat(64));
  await fillInput(user, within(dialog).getByLabelText("文件名"), "OpenGent-1.5.0.dmg");
  await fillInput(user, within(dialog).getByLabelText("文件大小（字节）"), "204800");
  await fillInput(user, within(dialog).getByLabelText("SHA-512（Base64）"), "AAAA==");
  await user.click(within(dialog).getByRole("button", { name: "登记版本" }));

  expect(createSpy).not.toHaveBeenCalled();
  expect(await within(dialog).findByText(/88 位 Base64/)).toBeVisible();

  const validSha512 = `${"A".repeat(86)}==`;
  const shaInput = within(dialog).getByLabelText("SHA-512（Base64）");
  await user.clear(shaInput);
  await fillInput(user, shaInput, validSha512);
  await user.click(within(dialog).getByRole("button", { name: "添加文件" }));
  const nameInputs = within(dialog).getAllByLabelText("文件名");
  const sizeInputs = within(dialog).getAllByLabelText("文件大小（字节）");
  const shaInputs = within(dialog).getAllByLabelText("SHA-512（Base64）");
  await fillInput(user, nameInputs[1]!, "OpenGent-1.5.0.dmg");
  await fillInput(user, sizeInputs[1]!, "1024");
  await fillInput(user, shaInputs[1]!, validSha512);
  await user.click(within(dialog).getByRole("button", { name: "登记版本" }));

  expect(createSpy).not.toHaveBeenCalled();
  expect((await within(dialog).findAllByText(/文件名不能重复/)).length).toBeGreaterThanOrEqual(1);
});

it("shows alignment warning when a published runtime min_client_version exceeds desktop policy", async () => {
  vi.spyOn(api.desktopReleases, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.desktopReleases, "getPolicy").mockResolvedValue({
    items: [
      {
        channel: "stable",
        recommended_version: "1.2.0",
        minimum_version: "1.0.0",
        update_url: "/downloads/desktop/stable/",
      },
    ],
  });
  setup([
    {
      id: "rtv_1",
      version: "0.6.0",
      image: `registry.example.com/opengent/runtime@sha256:${"a".repeat(64)}`,
      t3_version: "0.2.0",
      runtime_agent_version: "0.6.0",
      min_client_version: "1.3.0",
      agent_constraints: {},
      features: ["trusted_issuer"],
      status: "published",
      is_default: true,
      blocked_reason: "",
      created_at: "2026-10-20T08:00:00Z",
    },
  ]);

  const warning = await screen.findByTestId("desktop-runtime-policy-warning");
  expect(warning).toBeVisible();
  expect(warning).toHaveTextContent("0.6.0");
  expect(warning).toHaveTextContent("1.3.0");
});

it("caps datalist option DOM nodes to 50 for large release lists and filters dynamically", async () => {
  const manyReleases = Array.from({ length: 300 }, (_, i) => ({
    id: `drl_${i}`,
    version: `1.${Math.floor(i / 100)}.${i % 100}`,
    channel: "stable" as const,
    platform: "mac" as const,
    arch: "arm64",
    staging_percentage: 100,
    files: [],
    sha256: "a".repeat(64),
    created_by: "usr_super",
    created_at: "2026-10-15T08:00:00Z",
    updated_at: "2026-10-15T08:00:00Z",
  }));
  vi.spyOn(api.desktopReleases, "list").mockResolvedValue({ items: manyReleases });
  vi.spyOn(api.desktopReleases, "getPolicy").mockResolvedValue({
    items: [
      {
        channel: "stable",
        recommended_version: "",
        minimum_version: "",
        update_url: "/downloads/desktop/stable/",
      },
    ],
  });
  const user = userEvent.setup();
  setup();

  const stable = within(await screen.findByRole("form", { name: "稳定通道更新策略" }));
  const stableList = document.getElementById("desktop-stable-versions");
  expect(stableList?.querySelectorAll("option")).toHaveLength(50);

  await fillInput(user, stable.getByLabelText("推荐版本"), "1.2.99");
  await waitFor(() => {
    const values = Array.from(stableList?.querySelectorAll("option") ?? []).map((o) =>
      o.getAttribute("value"),
    );
    expect(values).toContain("1.2.99");
    expect(values.length).toBeLessThanOrEqual(50);
  });
});

it("cursor-paginates releases (page_size 50) and applies channel filter server-side", async () => {
  const listSpy = vi.spyOn(api.desktopReleases, "list").mockImplementation(async (args) => {
    const ch = args?.query?.channel;
    const token = args?.query?.page_token;
    if (ch === "beta") {
      return {
        items: [
          {
            id: "drl_beta_1",
            version: "2.0.0-beta.1",
            channel: "beta",
            platform: "mac",
            arch: "arm64",
            staging_percentage: 100,
            files: [],
            sha256: "a".repeat(64),
            created_by: "usr_super",
            created_at: "2026-10-15T08:00:00Z",
            updated_at: "2026-10-15T08:00:00Z",
          },
        ],
      };
    }
    if (token === "cur_2") {
      return {
        items: [
          {
            id: "drl_p2",
            version: "1.9.0",
            channel: "stable",
            platform: "mac",
            arch: "arm64",
            staging_percentage: 100,
            files: [],
            sha256: "a".repeat(64),
            created_by: "usr_super",
            created_at: "2026-10-14T08:00:00Z",
            updated_at: "2026-10-14T08:00:00Z",
          },
        ],
      };
    }
    return {
      items: [
        {
          id: "drl_p1",
          version: "1.10.0",
          channel: "stable",
          platform: "mac",
          arch: "arm64",
          staging_percentage: 100,
          files: [],
          sha256: "a".repeat(64),
          created_by: "usr_super",
          created_at: "2026-10-15T08:00:00Z",
          updated_at: "2026-10-15T08:00:00Z",
        },
      ],
      next_page_token: "cur_2",
    };
  });
  vi.spyOn(api.desktopReleases, "getPolicy").mockResolvedValue({ items: [] });

  const user = userEvent.setup();
  setup();
  expect(await screen.findByText("1.10.0")).toBeVisible();
  expect(listSpy).toHaveBeenCalledTimes(1);
  expect(listSpy).toHaveBeenLastCalledWith(
    expect.objectContaining({
      query: { page_size: 50 },
    }),
  );

  await user.click(screen.getByRole("button", { name: "下一页" }));
  expect(await screen.findByText("1.9.0")).toBeVisible();
  expect(listSpy).toHaveBeenLastCalledWith(
    expect.objectContaining({
      query: { page_size: 50, page_token: "cur_2" },
    }),
  );

  await user.click(screen.getByRole("combobox", { name: i18n.t("platform:desktop.channel") }));
  await user.click(
    await screen.findByRole("option", { name: i18n.t("platform:desktop.channels.beta") }),
  );
  expect(await screen.findByText("2.0.0-beta.1")).toBeVisible();
  expect(listSpy).toHaveBeenLastCalledWith(
    expect.objectContaining({
      query: { page_size: 50, channel: "beta" },
    }),
  );
});
