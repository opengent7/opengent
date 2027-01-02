import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vite-plus/test";

import { Textarea } from "~/components/ui/textarea";

afterEach(() => {
  cleanup();
});

describe("Textarea", () => {
  it("caps default auto-growing height with max-h-72 and overflow-y-auto alongside field-sizing-content", () => {
    render(<Textarea aria-label="Skill content" />);
    const el = screen.getByLabelText("Skill content");
    expect(el.className).toContain("field-sizing-content");
    expect(el.className).toContain("max-h-72");
    expect(el.className).toContain("overflow-y-auto");
  });

  it("allows callers to override max-h via className", () => {
    const { rerender } = render(<Textarea aria-label="Custom height" className="max-h-96" />);
    let el = screen.getByLabelText("Custom height");
    expect(el.className).toContain("max-h-96");
    expect(el.className).not.toContain("max-h-72");

    rerender(<Textarea aria-label="Custom height" className="max-h-none" />);
    el = screen.getByLabelText("Custom height");
    expect(el.className).toContain("max-h-none");
    expect(el.className).not.toContain("max-h-72");
  });
});
