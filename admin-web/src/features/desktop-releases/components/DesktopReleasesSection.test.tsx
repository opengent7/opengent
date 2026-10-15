import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { DesktopReleasesSection } from "~/features/desktop-releases/components/DesktopReleasesSection";

type Policy = components["schemas"]["DesktopChannelPolicy"];

afterEach(() => vi.restoreAllMocks());

function setup() {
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
  await user.type(stable.getByLabelText("推荐版本"), "1.2.0");
  await user.type(stable.getByLabelText("最低版本"), "1.0.0");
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
  await user.type(beta.getByLabelText("推荐版本"), "1.3.0-beta.1");
  await user.click(beta.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(policies.find((p) => p.channel === "beta")?.recommended_version).toBe("1.3.0-beta.1"),
  );
});

it("shows an empty state", async () => {
  vi.spyOn(api.desktopReleases, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.desktopReleases, "getPolicy").mockResolvedValue({ items: [] });
  setup();
  expect(await screen.findByText("暂无桌面端版本")).toBeVisible();
});
