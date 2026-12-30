import "~/i18n";

import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vite-plus/test";

import type { CustomImageSpec } from "~/features/custom-images/api";
import { SpecSummary } from "~/features/custom-images/components/SpecSummary";

afterEach(() => cleanup());

describe("SpecSummary", () => {
  it("mounts file content <pre> only while its <details> is open", () => {
    const spec: CustomImageSpec = {
      version: 1,
      files: Array.from({ length: 20 }, (_, i) => ({
        path: `/etc/conf-${i}.ini`,
        mode: "0644",
        content: `content-for-${i}`,
      })),
    };

    const { container } = render(<SpecSummary spec={spec} />);
    const detailsList = container.querySelectorAll("details");
    expect(detailsList).toHaveLength(20);
    expect(container.querySelectorAll("pre")).toHaveLength(0);
    expect(screen.queryByText("content-for-0")).toBeNull();

    const first = detailsList[0]!;
    first.open = true;
    fireEvent(first, new Event("toggle"));

    expect(container.querySelectorAll("pre")).toHaveLength(1);
    expect(screen.getByText("content-for-0")).toBeVisible();
    expect(screen.queryByText("content-for-1")).toBeNull();

    first.open = false;
    fireEvent(first, new Event("toggle"));

    expect(container.querySelectorAll("pre")).toHaveLength(0);
    expect(screen.queryByText("content-for-0")).toBeNull();
  });
});
