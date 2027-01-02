import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { CustomImage, CustomImageSpec } from "~/features/custom-images/api";
import { sameCustomImageSpec, SpecPreview } from "~/features/custom-images/components/SpecPreview";
import { SpecTab } from "~/features/custom-images/components/SpecTab";
import * as schemaModule from "~/features/custom-images/schema";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  useBlocker: () => ({ status: "idle", reset: vi.fn(), proceed: vi.fn() }),
}));

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const IMAGE: CustomImage = {
  id: "cim_1",
  key: "dev-image",
  name: "dev-image",
  description: "",
  scope: "tenant",
  status: "active",
  latest_revision: 1,
  pending_revisions: 0,
  auto_rebuild: false,
  allowed_project_ids: [],
  verification: {},
  created_by: "usr_1",
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
};

describe("sameCustomImageSpec boundary matrix", () => {
  const base: CustomImageSpec = {
    version: 2,
    providers: ["claude-code", "codex"],
    apt: ["curl", "git"],
    npm: ["typescript@5.9.3"],
    pip: ["ruff==0.6.0"],
    path_prepend: ["/opt/tools/bin"],
    env: { NODE_ENV: "production", LANG: "C.UTF-8" },
    files: [{ path: "/etc/motd", mode: "0644", content: "hello" }],
    run: ["echo ok"],
  };

  it.each([
    [
      "identical deep copy",
      { ...base, env: { ...base.env }, files: base.files?.map((f) => ({ ...f })) },
      true,
    ],
    ["version changed", { ...base, version: 1 }, false],
    ["providers changed", { ...base, providers: ["claude-code"] }, false],
    ["apt changed", { ...base, apt: ["curl"] }, false],
    ["npm changed", { ...base, npm: ["typescript@5.8.0"] }, false],
    ["pip changed", { ...base, pip: [] }, false],
    ["path_prepend changed", { ...base, path_prepend: undefined }, false],
    ["env value changed", { ...base, env: { NODE_ENV: "development", LANG: "C.UTF-8" } }, false],
    ["env key count changed", { ...base, env: { NODE_ENV: "production" } }, false],
    [
      "file mode changed",
      { ...base, files: [{ path: "/etc/motd", mode: "0600", content: "hello" }] },
      false,
    ],
    ["file mode omitted", { ...base, files: [{ path: "/etc/motd", content: "hello" }] }, false],
    ["run changed", { ...base, run: ["echo nope"] }, false],
  ] as [string, CustomImageSpec, boolean][])("%s -> %s", (_name, candidate, expected) => {
    expect(sameCustomImageSpec(base, candidate)).toBe(expected);
  });
});

describe("SpecTab RevisionEditor isolation and dirty parity", () => {
  function mockRevisions() {
    vi.spyOn(api.customImages, "listRevisions").mockResolvedValue({
      items: [
        {
          id: "cir_1",
          custom_image_id: "cim_1",
          revision: 1,
          approval_status: "approved",
          spec: { version: 1, apt: ["curl", "git"] },
          spec_hash: "sha256:initial",
          dockerfile: "FROM base\nRUN apt-get install curl git",
          created_by: "usr_1",
          created_at: "2026-01-01T00:00:00Z",
        },
      ] as never,
    });
    return vi.spyOn(api.customImages, "renderSpec").mockResolvedValue({
      valid: true,
      spec_hash: "sha256:preview",
      dockerfile: "FROM base",
      profile_script: "",
      violations: [],
    });
  }

  it("tracks dirty state across initial -> edit -> revert -> clean and exits cleanly", async () => {
    const user = userEvent.setup();
    mockRevisions();

    renderWithQueryClient(<SpecTab tenant="acme" image={IMAGE} canManage />);
    await user.click(await screen.findByRole("button", { name: i18n.t("customImages:editSpec") }));

    const aptInput = await screen.findByLabelText(i18n.t("customImages:spec.apt"));
    const saveBtn = screen.getByRole("button", { name: i18n.t("customImages:saveRevision") });
    expect(saveBtn).toBeDisabled();

    fireEvent.change(aptInput, { target: { value: "curl\ngit\njq" } });
    await waitFor(() => expect(saveBtn).toBeEnabled());
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.cancel") }));
    expect(await screen.findByText(i18n.t("common:unsavedChanges.title"))).toBeVisible();
    await user.click(
      screen.getAllByRole("button", { name: i18n.t("common:actions.cancel") }).at(-1)!,
    );
    await waitFor(() =>
      expect(screen.queryByText(i18n.t("common:unsavedChanges.title"))).not.toBeInTheDocument(),
    );

    fireEvent.change(aptInput, { target: { value: "curl\ngit" } });
    await waitFor(() => expect(saveBtn).toBeDisabled());
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.cancel") }));
    expect(
      await screen.findByRole("button", { name: i18n.t("customImages:editSpec") }),
    ).toBeVisible();
  });

  it("isolates live preview keystrokes without calling toSpec or JSON.parse on each keystroke", async () => {
    const renderSpy = mockRevisions();
    const toSpecSpy = vi.spyOn(schemaModule, "toSpec");
    const jsonParseSpy = vi.spyOn(JSON, "parse");

    renderWithQueryClient(<SpecTab tenant="acme" image={IMAGE} canManage />);
    fireEvent.click(await screen.findByRole("button", { name: i18n.t("customImages:editSpec") }));
    const aptInput = await screen.findByLabelText(i18n.t("customImages:spec.apt"));
    await waitFor(() => expect(renderSpy).toHaveBeenCalledTimes(1));

    const toSpecBefore = toSpecSpy.mock.calls.length;
    const jsonParseBefore = jsonParseSpy.mock.calls.length;

    let val = "curl\ngit\n";
    for (const ch of "postgresql") {
      val += ch;
      fireEvent.change(aptInput, { target: { value: val } });
    }

    expect(toSpecSpy.mock.calls.length).toBe(toSpecBefore);
    expect(jsonParseSpy.mock.calls.length).toBe(jsonParseBefore);

    await waitFor(
      () =>
        expect(renderSpy).toHaveBeenLastCalledWith(
          expect.objectContaining({
            body: { spec: { version: 1, apt: ["curl", "git", "postgresql"] } },
          }),
        ),
      { timeout: 1500 },
    );
    expect(toSpecSpy.mock.calls.length).toBe(toSpecBefore + 1);
    expect(jsonParseSpy.mock.calls.length).toBe(jsonParseBefore);
  });

  it("debounces direct SpecPreview updates structurally without resetting on identical copies", async () => {
    vi.useFakeTimers();
    const renderSpy = vi.spyOn(api.customImages, "renderSpec").mockResolvedValue({
      valid: true,
      spec_hash: "sha256:ok",
      dockerfile: "FROM base",
      profile_script: "",
      violations: [],
    });

    const { rerender } = renderWithQueryClient(
      <SpecPreview tenant="acme" spec={{ version: 1, apt: ["curl"] }} />,
    );
    await act(async () => {
      await Promise.resolve();
    });
    expect(renderSpy).toHaveBeenCalledTimes(1);

    rerender(<SpecPreview tenant="acme" spec={{ version: 1, apt: ["curl"] }} />);
    await act(async () => {
      vi.advanceTimersByTime(500);
      await Promise.resolve();
    });
    expect(renderSpy).toHaveBeenCalledTimes(1);

    rerender(<SpecPreview tenant="acme" spec={{ version: 1, apt: ["curl", "jq"] }} />);
    await act(async () => {
      vi.advanceTimersByTime(200);
    });
    rerender(<SpecPreview tenant="acme" spec={{ version: 1, apt: ["curl"] }} />);
    await act(async () => {
      vi.advanceTimersByTime(500);
      await Promise.resolve();
    });
    expect(renderSpy).toHaveBeenCalledTimes(1);

    rerender(<SpecPreview tenant="acme" spec={{ version: 1, apt: ["curl", "jq"] }} />);
    await act(async () => {
      vi.advanceTimersByTime(450);
      await Promise.resolve();
    });
    expect(renderSpy).toHaveBeenCalledTimes(2);
  });

  it("preserves DockerfileViewer width anchor across vertical scroll, renders explicit blank-line boxes, and copies full text", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });
    const widestEarlyLine = `RUN echo "widest-line-${"W".repeat(220)}"`;
    const dockerfileLines = Array.from({ length: 150 }, (_, i) => {
      if (i === 1) return widestEarlyLine;
      if (i === 144 || i === 145 || i === 146 || i === 149) return "";
      return `RUN echo "line-${String(i + 1).padStart(4, "0")}"`;
    });
    const fullDockerfile = dockerfileLines.join("\n");
    const profileScript = Array.from({ length: 150 }, (_, i) => {
      if (i === 2) return `export VERY_LONG_PROFILE="${"P".repeat(210)}"`;
      if (i === 145 || i === 146 || i === 149) return "";
      return `export VAR_${i + 1}=${i + 1}`;
    }).join("\n");

    vi.spyOn(api.customImages, "listRevisions").mockResolvedValue({
      items: [
        {
          custom_image_id: IMAGE.id,
          revision: 1,
          approval_status: "approved",
          spec: { version: 1, apt: ["curl"] },
          spec_hash: "sha256:long",
          dockerfile: fullDockerfile,
          created_at: "2026-10-23T08:00:00Z",
        },
      ],
    } as never);

    const { container, unmount } = renderWithQueryClient(
      <SpecTab tenant="acme" image={IMAGE} canManage={false} />,
    );
    await screen.findByText(/line-0001/);
    const pre = container.querySelector("pre")!;
    expect(pre.textContent!.length).toBeLessThan(10_000);
    const anchor = pre.querySelector('[data-slot="dockerfile-width-anchor"]')!;
    expect(anchor.textContent).toBe(widestEarlyLine);

    pre.scrollTop = 150 * 20;
    fireEvent.scroll(pre);
    await act(async () => {
      await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
    });

    expect(pre.querySelector('[data-slot="dockerfile-width-anchor"]')?.textContent).toBe(
      widestEarlyLine,
    );
    const blankLine145 = pre.querySelector('[data-line="145"]');
    const blankLine146 = pre.querySelector('[data-line="146"]');
    const trailingBlank150 = pre.querySelector('[data-line="150"]');
    expect(blankLine145).toHaveClass("h-5", "leading-5");
    expect(blankLine145?.textContent).toBe("\u00a0");
    expect(blankLine146?.textContent).toBe("\u00a0");
    expect(trailingBlank150).toHaveClass("h-5", "leading-5");
    expect(trailingBlank150?.textContent).toBe("\u00a0");
    expect(pre.querySelector('[data-line="149"]')?.textContent).toBe('RUN echo "line-0149"');

    await user.click(screen.getByRole("button", { name: "复制 Dockerfile" }));
    expect(writeText).toHaveBeenCalledWith(fullDockerfile);
    unmount();

    vi.spyOn(api.customImages, "renderSpec").mockResolvedValue({
      valid: true,
      spec_hash: "sha256:preview",
      dockerfile: fullDockerfile,
      profile_script: profileScript,
      violations: [],
    });
    const preview = renderWithQueryClient(
      <SpecPreview tenant="acme" spec={{ version: 1, apt: ["curl"] }} debounceMs={0} />,
    );
    await screen.findByText(/line-0001/);
    const pres = preview.container.querySelectorAll("pre");
    expect(pres).toHaveLength(2);
    const profilePre = pres[1]!;
    expect(profilePre.querySelector('[data-slot="dockerfile-width-anchor"]')?.textContent).toBe(
      `export VERY_LONG_PROFILE="${"P".repeat(210)}"`,
    );
    profilePre.scrollTop = 150 * 20;
    fireEvent.scroll(profilePre);
    await act(async () => {
      await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
    });
    expect(profilePre.querySelector('[data-slot="dockerfile-width-anchor"]')?.textContent).toBe(
      `export VERY_LONG_PROFILE="${"P".repeat(210)}"`,
    );
    expect(profilePre.querySelector('[data-line="146"]')?.textContent).toBe("\u00a0");
    expect(profilePre.querySelector('[data-line="150"]')?.textContent).toBe("\u00a0");
  });
});
