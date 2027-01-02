import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vite-plus/test";

import { AffectedRouteGroupsAlert } from "~/features/model-gateway/components/AffectedRouteGroupsAlert";

describe("AffectedRouteGroupsAlert", () => {
  it("keeps flex spacers non-shrinking and reaches the final item on large lists", async () => {
    const items = Array.from({ length: 200 }, (_, i) => ({
      id: `rg-${i}`,
      name: `Route Group ${i}`,
      modelSlug: `slug-${String(i).padStart(3, "0")}`,
      impact: "disable" as const,
      decisionModelCleared: false,
    }));

    render(<AffectedRouteGroupsAlert items={items} />);

    const alert = screen.getByTestId("affected-route-groups");
    const list = alert.querySelector("ul")!;
    expect(list.querySelectorAll("[data-virtual-index]").length).toBeLessThan(35);
    expect(within(list).getByText("Route Group 0")).toBeInTheDocument();
    expect(within(list).queryByText("Route Group 199")).toBeNull();

    const initialBottomSpacer = list.querySelector('li[data-slot="list-spacer"]:last-child');
    expect(initialBottomSpacer).not.toBeNull();
    expect(initialBottomSpacer?.className).toContain("shrink-0");

    list.scrollTop = 100 * 24;
    fireEvent.scroll(list);
    await waitFor(() => expect(within(list).getByText("Route Group 100")).toBeInTheDocument());
    const midSpacers = list.querySelectorAll('li[data-slot="list-spacer"]');
    expect(midSpacers.length).toBe(2);
    for (const spacer of midSpacers) {
      expect(spacer.className).toContain("shrink-0");
    }

    list.scrollTop = 200 * 24;
    fireEvent.scroll(list);
    await waitFor(() => expect(within(list).getByText("Route Group 199")).toBeInTheDocument());
    expect(list.querySelector('li[data-slot="list-spacer"]:last-child')).toBeNull();
  });
});
