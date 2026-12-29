import "~/i18n";

import type { components } from "@opengent/sdk";
import { fireEvent, render, screen } from "@testing-library/react";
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
    await user.type(nameInput, "custom-600");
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
    await user.type(filterInput, "skill-0987");
    expect(await screen.findByRole("checkbox", { name: /Skill 0987/ })).toBeChecked();
    expect(screen.getAllByRole("checkbox")).toHaveLength(1);

    await user.clear(filterInput);
    await user.type(filterInput, "no-such-skill-match");
    expect(await screen.findByText(i18n.t("common:table.noMatch"))).toBeVisible();

    await user.clear(filterInput);
    expect(await screen.findByRole("checkbox", { name: /Skill 0000/ })).toBeChecked();
  });
});
