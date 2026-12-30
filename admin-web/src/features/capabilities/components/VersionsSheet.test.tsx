import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { VersionsSheet } from "~/features/capabilities/components/VersionsSheet";
import { renderWithQueryClient } from "~/test/render";

function makeVersion(version: number, findingsCount = 3) {
  return {
    id: `ver_${version}`,
    version,
    sha256: `sha_${version}`.padEnd(64, "0"),
    size_bytes: 2048,
    source: { type: "upload" as const },
    git_commit: "",
    created_at: "2026-10-01T00:00:00Z",
    scan_status: "warn" as const,
    scan_report: {
      score: 42,
      findings: Array.from({ length: findingsCount }, (_, idx) => ({
        rule_id: `RULE_${version}_${idx}`,
        severity: "medium" as const,
        path: `src/file_${idx}.ts`,
        line: idx + 1,
        message: `Finding v${version} #${idx}`,
      })),
    },
  };
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("VersionsSheet", () => {
  it("expands current version scan findings by default and collapses historical versions behind an accessible toggle", async () => {
    vi.spyOn(api.skills, "listVersions").mockResolvedValue({
      items: [makeVersion(3, 2), makeVersion(2, 2), makeVersion(1, 2)],
    } as never);
    const user = userEvent.setup();

    renderWithQueryClient(
      <VersionsSheet
        tenant="acme"
        kind="skill"
        id="sk_1"
        name="demo"
        current={3}
        onClose={() => {}}
      />,
    );

    expect(await screen.findByText("Finding v3 #0")).toBeVisible();
    expect(screen.queryByText("Finding v2 #0")).toBeNull();
    expect(screen.queryByText("Finding v1 #0")).toBeNull();

    const toggles = screen
      .getAllByRole("button")
      .filter((btn) => btn.hasAttribute("aria-expanded"));
    expect(toggles).toHaveLength(3);
    expect(toggles[0]).toHaveAttribute("aria-expanded", "true");
    expect(toggles[1]).toHaveAttribute("aria-expanded", "false");
    expect(toggles[2]).toHaveAttribute("aria-expanded", "false");

    await user.click(toggles[1]!);
    expect(toggles[1]).toHaveAttribute("aria-expanded", "true");
    expect(await screen.findByText("Finding v2 #0")).toBeVisible();

    await user.click(toggles[1]!);
    expect(toggles[1]).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByText("Finding v2 #0")).toBeNull();
  });

  it("windows long version lists above 50 items via useRowWindow", async () => {
    const versions = Array.from({ length: 150 }, (_, i) => makeVersion(150 - i, 4));
    vi.spyOn(api.skills, "listVersions").mockResolvedValue({ items: versions } as never);

    renderWithQueryClient(
      <VersionsSheet
        tenant="acme"
        kind="skill"
        id="sk_1"
        name="demo"
        current={150}
        onClose={() => {}}
      />,
    );

    expect(await screen.findByText("v150")).toBeVisible();
    const dialog = screen.getByRole("dialog");
    expect(screen.queryByText("v1")).toBeNull();
    expect(dialog.querySelectorAll("li").length).toBe(4);
  });
});
