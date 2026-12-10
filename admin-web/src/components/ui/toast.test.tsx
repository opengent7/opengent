import { act, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vite-plus/test";

import { Toaster, toast } from "~/components/ui/toast";

describe("Toaster placement", () => {
  it("anchors the toast viewport at top-center so bottom-right save buttons stay unobstructed", async () => {
    render(
      <Toaster>
        <button type="button">保存</button>
      </Toaster>,
    );

    await act(async () => {
      toast.add({ type: "success", title: "设置已保存" });
    });

    const viewport = document.querySelector('[data-slot="toast-viewport"]');
    expect(viewport).not.toBeNull();
    expect(viewport?.className).toContain("top-4");
    expect(viewport?.className).not.toContain("bottom-4");
    expect(viewport?.className).not.toContain("sm:right-4");
    expect(await screen.findByText("设置已保存")).toBeVisible();
  });
});
