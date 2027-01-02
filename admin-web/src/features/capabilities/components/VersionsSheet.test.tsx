import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { VersionsSheet } from "~/features/capabilities/components/VersionsSheet";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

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

  it("batches long version lists at 50 without unmounting tall expanded findings and reveals batches on Show more", async () => {
    const versions = Array.from({ length: 150 }, (_, i) => {
      const version = 150 - i;
      return makeVersion(version, version === 150 ? 40 : 4);
    });
    vi.spyOn(api.skills, "listVersions").mockResolvedValue({ items: versions } as never);
    const user = userEvent.setup();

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
    expect(screen.getByText("Finding v150 #0")).toBeVisible();
    expect(screen.getByText("Finding v150 #39")).toBeVisible();
    expect(screen.getByText("v101")).toBeVisible();
    expect(screen.queryByText("v100")).toBeNull();

    const dialog = screen.getByRole("dialog");
    expect(dialog.querySelectorAll("li").length).toBe(40);

    const toggles = screen
      .getAllByRole("button")
      .filter((btn) => btn.hasAttribute("aria-expanded"));
    await user.click(toggles[1]!);
    expect(await screen.findByText("Finding v149 #3")).toBeVisible();
    expect(screen.getByText("Finding v150 #39")).toBeVisible();
    expect(dialog.querySelectorAll("li").length).toBe(44);

    const showMore = screen.getByRole("button", { name: i18n.t("common:actions.showMore") });
    await user.click(showMore);
    expect(await screen.findByText("v51")).toBeVisible();
    expect(screen.queryByText("v50")).toBeNull();

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(await screen.findByText("v1")).toBeVisible();
    expect(screen.queryByRole("button", { name: i18n.t("common:actions.showMore") })).toBeNull();
  });

  it("always includes current version in initial batch even when it appears past index 50", async () => {
    const versions = Array.from({ length: 70 }, (_, i) => makeVersion(70 - i, 2));
    vi.spyOn(api.skills, "listVersions").mockResolvedValue({ items: versions } as never);

    renderWithQueryClient(
      <VersionsSheet
        tenant="acme"
        kind="skill"
        id="sk_1"
        name="demo"
        current={1}
        onClose={() => {}}
      />,
    );

    expect(await screen.findByText("v1")).toBeVisible();
    expect(screen.getByText("Finding v1 #0")).toBeVisible();
    expect(screen.getByText("v70")).toBeVisible();
  });

  it("resets batch count and expanded historical findings across A -> B -> A scope switches", async () => {
    const scopeA = Array.from({ length: 120 }, (_, i) => makeVersion(120 - i, 2));
    const scopeB = Array.from({ length: 10 }, (_, i) => makeVersion(10 - i, 1));
    vi.spyOn(api.skills, "listVersions").mockImplementation(
      async (args) =>
        ({
          items: args?.path?.skill === "sk_a" ? scopeA : scopeB,
        }) as never,
    );
    const user = userEvent.setup();

    const { rerender } = renderWithQueryClient(
      <VersionsSheet
        tenant="acme"
        kind="skill"
        id="sk_a"
        name="Skill A"
        current={120}
        onClose={() => {}}
      />,
    );

    expect(await screen.findByText("v120")).toBeVisible();
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(await screen.findByText("v21")).toBeVisible();

    const togglesA = screen
      .getAllByRole("button")
      .filter((btn) => btn.hasAttribute("aria-expanded"));
    await user.click(togglesA[1]!);
    expect(await screen.findByText("Finding v119 #0")).toBeVisible();

    rerender(
      <VersionsSheet
        tenant="acme"
        kind="skill"
        id="sk_b"
        name="Skill B"
        current={10}
        onClose={() => {}}
      />,
    );
    expect(await screen.findByText("v10")).toBeVisible();

    rerender(
      <VersionsSheet
        tenant="acme"
        kind="skill"
        id="sk_a"
        name="Skill A"
        current={120}
        onClose={() => {}}
      />,
    );
    expect(await screen.findByText("v120")).toBeVisible();
    expect(screen.queryByText("v21")).toBeNull();
    expect(screen.queryByText("Finding v119 #0")).toBeNull();
  });

  it("paginates 5,000 variable-height wrapping findings without fixed-height spacers and reaches Finding #4999", async () => {
    const user = userEvent.setup();
    const version = makeVersion(1, 5000);
    version.scan_report.findings[0] = {
      ...version.scan_report.findings[0]!,
      path: `${"very/deep/nested/directory/".repeat(5)}file_0.ts`,
      message: `Finding v1 #0 ${"wrapping detail text ".repeat(12)}`,
    };
    vi.spyOn(api.skills, "listVersions").mockResolvedValue({
      items: [version],
    } as never);

    renderWithQueryClient(
      <VersionsSheet
        tenant="acme"
        kind="skill"
        id="sk_1"
        name="demo"
        current={1}
        onClose={() => {}}
      />,
    );

    expect(await screen.findByText(/Finding v1 #0/)).toBeVisible();
    const dialog = screen.getByRole("dialog");
    const lis = dialog.querySelectorAll("li");
    expect(lis).toHaveLength(30);
    expect(screen.queryByText("Finding v1 #4999")).toBeNull();

    await user.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));
    expect(await screen.findByText("Finding v1 #30")).toBeVisible();
    expect(screen.queryByText(/Finding v1 #0/)).toBeNull();

    const searchInput = screen.getByRole("textbox", {
      name: i18n.t("common:search.placeholderGeneric"),
    });
    await fillInput(user, searchInput, "4999");
    expect(await screen.findByText("Finding v1 #4999", {}, { timeout: 2000 })).toBeVisible();
  });
});
