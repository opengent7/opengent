import "~/i18n";
import { fillInput } from "~/test/render";

import type { components } from "@opengent/sdk";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vite-plus/test";

import type { ProbeSkillCandidate } from "~/features/capabilities/api";
import { SkillCandidateList } from "~/features/capabilities/components/SkillCreateParts";
import { i18n } from "~/i18n";

type ImportItemResult = components["schemas"]["ImportSkillItemResult"];

function makeCandidates(count: number): ProbeSkillCandidate[] {
  return Array.from({ length: count }, (_, i) => ({
    path: `skills/group-${Math.floor(i / 50)}/skill-${String(i).padStart(4, "0")}`,
    name: `Skill ${String(i).padStart(4, "0")}`,
    suggested_name: `skill-${String(i).padStart(4, "0")}`,
    description: `Automates workflow step ${i}`,
    conflict: i === 5,
  }));
}

function Harness({
  candidates,
  initialSelected,
  results = {},
}: {
  candidates: readonly ProbeSkillCandidate[];
  initialSelected?: readonly string[];
  results?: Record<string, ImportItemResult>;
}) {
  const [selectedPaths, setSelectedPaths] = useState<Set<string>>(
    () => new Set(initialSelected ?? candidates.filter((c) => !c.conflict).map((c) => c.path)),
  );
  const [customNames, setCustomNames] = useState<Record<string, string>>({});

  return (
    <SkillCandidateList
      idPrefix="test-skill"
      candidates={candidates}
      selectedPaths={selectedPaths}
      customNames={customNames}
      duplicateNames={new Set()}
      results={results}
      onToggle={(path, checked) => {
        setSelectedPaths((prev) => {
          const next = new Set(prev);
          if (checked) next.add(path);
          else next.delete(path);
          return next;
        });
      }}
      onSelectAll={() =>
        setSelectedPaths(
          new Set(
            candidates
              .filter((c) => !c.conflict && results[c.path]?.status !== "created")
              .map((c) => c.path),
          ),
        )
      }
      onClearAll={() => setSelectedPaths(new Set())}
      onNameChange={(path, name) => setCustomNames((prev) => ({ ...prev, [path]: name }))}
    />
  );
}

describe("SkillCandidateList", () => {
  it("renders empty alert when no candidates exist", () => {
    render(<Harness candidates={[]} />);
    expect(screen.getByText(i18n.t("capabilities:skill.import.noCandidates"))).toBeVisible();
  });

  it.each([
    { count: 1, expectFilter: false, expectVirtualized: false },
    { count: 8, expectFilter: false, expectVirtualized: false },
    { count: 9, expectFilter: true, expectVirtualized: false },
    { count: 40, expectFilter: true, expectVirtualized: false },
    { count: 41, expectFilter: true, expectVirtualized: true },
    { count: 1500, expectFilter: true, expectVirtualized: true },
  ])(
    "respects filter and virtualization thresholds at N=$count",
    ({ count, expectFilter, expectVirtualized }) => {
      const { container } = render(<Harness candidates={makeCandidates(count)} />);
      const filterInput = screen.queryByPlaceholderText(
        i18n.t("capabilities:skill.import.filterPlaceholder"),
      );
      expect(Boolean(filterInput)).toBe(expectFilter);

      const checkboxes = screen.getAllByRole("checkbox");
      const spacers = container.querySelectorAll('.overflow-y-auto > div[aria-hidden="true"]');
      if (expectVirtualized) {
        expect(checkboxes.length).toBeLessThan(25);
        expect(spacers.length).toBeGreaterThanOrEqual(1);
      } else {
        expect(checkboxes).toHaveLength(count);
        expect(spacers).toHaveLength(0);
      }
    },
  );

  it("supports scrolling, checkbox toggling, target-name input editing, and select-all across 1,200 candidates", async () => {
    const user = userEvent.setup();
    const candidates = makeCandidates(1200);
    const { container } = render(
      <Harness
        candidates={candidates}
        initialSelected={[candidates[0]!.path, candidates[600]!.path]}
      />,
    );

    const scroller = container.querySelector(".overflow-y-auto") as HTMLDivElement;
    scroller.scrollTop = 600 * 84;
    fireEvent.scroll(scroller);

    const box600 = await screen.findByRole("checkbox", { name: /Skill 0600/ });
    expect(box600).toBeChecked();

    const nameInput = screen.getByLabelText(
      i18n.t("capabilities:skill.import.targetName", { name: "Skill 0600" }),
    ) as HTMLInputElement;
    expect(nameInput.value).toBe("skill-0600");
    await user.clear(nameInput);
    await fillInput(user, nameInput, "custom-600");
    expect(nameInput.value).toBe("custom-600");
    expect(scroller.scrollTop).toBe(600 * 84);

    await user.click(box600);
    expect(box600).not.toBeChecked();
    expect(
      screen.queryByLabelText(
        i18n.t("capabilities:skill.import.targetName", { name: "Skill 0600" }),
      ),
    ).toBeNull();

    await user.click(
      screen.getByRole("button", { name: i18n.t("capabilities:skill.import.selectAll") }),
    );
    expect(
      screen.getByText(
        i18n.t("capabilities:skill.import.foundCount", { selected: 1199, total: 1200 }),
      ),
    ).toBeVisible();

    await user.click(
      screen.getByRole("button", { name: i18n.t("capabilities:skill.import.selectNone") }),
    );
    expect(
      screen.getByText(
        i18n.t("capabilities:skill.import.foundCount", { selected: 0, total: 1200 }),
      ),
    ).toBeVisible();
  });

  it("filters 1,000 candidates to exact matches and shows empty match message when none match", async () => {
    const user = userEvent.setup();
    render(<Harness candidates={makeCandidates(1000)} />);

    const filterInput = screen.getByPlaceholderText(
      i18n.t("capabilities:skill.import.filterPlaceholder"),
    );
    await fillInput(user, filterInput, "skill-0987");
    expect(await screen.findByRole("checkbox", { name: /Skill 0987/ })).toBeChecked();
    expect(screen.getAllByRole("checkbox")).toHaveLength(1);

    await user.clear(filterInput);
    await fillInput(user, filterInput, "no-such-skill-match");
    expect(await screen.findByText(i18n.t("common:table.noMatch"))).toBeVisible();

    await user.clear(filterInput);
    expect(await screen.findByRole("checkbox", { name: /Skill 0000/ })).toBeChecked();
  });

  it("preserves scrollTop and reaches the last row when selected rows exceed estimated height", async () => {
    const user = userEvent.setup();
    const candidates = makeCandidates(200);
    const { container } = render(
      <Harness candidates={candidates} initialSelected={candidates.map((c) => c.path)} />,
    );

    const scroller = container.querySelector(".overflow-y-auto") as HTMLDivElement;
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 240 });
    Object.defineProperty(scroller, "scrollHeight", { configurable: true, value: 24000 });

    const realBottom = 24000 - 240;
    scroller.scrollTop = realBottom;
    fireEvent.scroll(scroller);

    const lastBox = await screen.findByRole("checkbox", { name: /Skill 0199/ });
    expect(scroller.scrollTop).toBe(realBottom);
    const lastItem = lastBox.closest('[role="listitem"]');
    expect(lastItem?.getAttribute("aria-setsize")).toBe("200");
    expect(lastItem?.getAttribute("aria-posinset")).toBe("200");

    const lastInput = screen.getByLabelText(
      i18n.t("capabilities:skill.import.targetName", { name: "Skill 0199" }),
    ) as HTMLInputElement;
    await user.clear(lastInput);
    await fillInput(user, lastInput, "renamed-199");
    expect(lastInput.value).toBe("renamed-199");
    expect(scroller.scrollTop).toBe(realBottom);

    scroller.scrollTop = 26000;
    fireEvent.scroll(scroller);
    await waitFor(() => expect(scroller.scrollTop).toBe(realBottom));
  });

  it("exposes listitem ARIA positions, navigates off-window checkboxes by keyboard, skips created rows, and preserves target-name input keys", async () => {
    const user = userEvent.setup();
    const candidates = makeCandidates(200);
    const createdPath = candidates[1]!.path;
    render(
      <Harness
        candidates={candidates}
        initialSelected={[candidates[0]!.path]}
        results={{
          [createdPath]: {
            path: createdPath,
            name: "skill-0001",
            status: "created",
          },
        }}
      />,
    );

    const list = screen.getByRole("list", {
      name: i18n.t("capabilities:tabs.skills"),
    });
    const initialItems = list.querySelectorAll('[role="listitem"]');
    expect(initialItems.length).toBeGreaterThan(0);
    expect(initialItems.length).toBeLessThan(25);
    expect(initialItems[0]?.getAttribute("aria-setsize")).toBe("200");
    expect(initialItems[0]?.getAttribute("aria-posinset")).toBe("1");
    expect(screen.queryByRole("checkbox", { name: /Skill 0199/ })).toBeNull();
    expect(screen.queryByRole("checkbox", { name: /Skill 0010/ })).toBeNull();

    const firstBox = screen.getByRole("checkbox", { name: /Skill 0000/ });
    firstBox.focus();

    await user.keyboard("{ArrowDown}");
    await waitFor(() => expect(screen.getByRole("checkbox", { name: /Skill 0002/ })).toHaveFocus());

    await user.keyboard("{ArrowUp}");
    await waitFor(() => expect(firstBox).toHaveFocus());

    await user.keyboard("{End}");
    const lastBox = await screen.findByRole("checkbox", { name: /Skill 0199/ });
    await waitFor(() => expect(lastBox).toHaveFocus());
    expect(lastBox.closest('[role="listitem"]')?.getAttribute("aria-posinset")).toBe("200");

    await user.keyboard("{Home}");
    const topBox = await screen.findByRole("checkbox", { name: /Skill 0000/ });
    await waitFor(() => expect(topBox).toHaveFocus());

    for (let step = 0; step < 5; step += 1) {
      await user.keyboard("{PageDown}");
    }
    const box10 = await screen.findByRole("checkbox", { name: /Skill 0010/ });
    await waitFor(() => expect(box10).toHaveFocus());
    expect(box10.closest('[role="listitem"]')?.getAttribute("aria-posinset")).toBe("11");

    await user.keyboard("{PageUp}");
    const box8 = await screen.findByRole("checkbox", { name: /Skill 0008/ });
    await waitFor(() => expect(box8).toHaveFocus());

    await user.keyboard("{Home}");
    await screen.findByRole("checkbox", { name: /Skill 0000/ });
    const nameInput = screen.getByLabelText(
      i18n.t("capabilities:skill.import.targetName", { name: "Skill 0000" }),
    ) as HTMLInputElement;
    nameInput.focus();
    await user.keyboard("{End}{Home}{ArrowDown}{ArrowUp}{PageDown}");
    expect(nameInput).toHaveFocus();
    expect(screen.queryByRole("checkbox", { name: /Skill 0199/ })).toBeNull();
  });
});
