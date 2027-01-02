import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vite-plus/test";

import { AffectedPoliciesAlert } from "~/features/model-gateway/components/AffectedPoliciesAlert";

describe("AffectedPoliciesAlert", () => {
  it("virtualizes 1,500 affected policies with shrink-0 spacers and scrolls to the final item", async () => {
    const items = Array.from({ length: 1500 }, (_, i) => ({
      id: `pol_${i}`,
      name: `Affected Policy ${String(i).padStart(4, "0")}`,
      will_disable: i % 2 === 0,
    }));

    render(<AffectedPoliciesAlert items={items} />);

    const alert = screen.getByTestId("affected-policies");
    const list = alert.querySelector("ul")!;
    expect(list.querySelectorAll("[data-virtual-index]").length).toBeLessThan(35);
    expect(within(list).getByText("Affected Policy 0000")).toBeInTheDocument();
    expect(within(list).queryByText("Affected Policy 1499")).toBeNull();

    const initialBottomSpacer = list.querySelector('li[data-slot="list-spacer"]:last-child');
    expect(initialBottomSpacer).not.toBeNull();
    expect(initialBottomSpacer?.className).toContain("shrink-0");

    list.scrollTop = 750 * 26;
    fireEvent.scroll(list);
    await waitFor(() => expect(within(list).getByText("Affected Policy 0750")).toBeInTheDocument());
    const midSpacers = list.querySelectorAll('li[data-slot="list-spacer"]');
    expect(midSpacers.length).toBe(2);
    for (const spacer of midSpacers) {
      expect(spacer.className).toContain("shrink-0");
    }

    list.scrollTop = 1500 * 26;
    fireEvent.scroll(list);
    await waitFor(() => expect(within(list).getByText("Affected Policy 1499")).toBeInTheDocument());
    expect(list.querySelector('li[data-slot="list-spacer"]:last-child')).toBeNull();
  });

  it("renders footer even when items list is empty and returns null when both are empty", () => {
    const { container, rerender } = render(<AffectedPoliciesAlert items={[]} />);
    expect(container.firstChild).toBeNull();

    rerender(
      <AffectedPoliciesAlert
        items={[]}
        title="Cascade impact"
        testId="custom-impact"
        footer={<p>2 virtual keys affected</p>}
      />,
    );
    const alert = screen.getByTestId("custom-impact");
    expect(alert).toHaveTextContent("Cascade impact");
    expect(alert).toHaveTextContent("2 virtual keys affected");
    expect(alert.querySelector("ul")).toBeNull();
  });
});
