import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vite-plus/test";

import { BrandMark } from "~/components/BrandMark";

afterEach(cleanup);

describe("BrandMark", () => {
  it("falls back to the initial-letter badge when light and dark share the same broken asset ID", () => {
    render(<BrandMark label="Acme" lightAssetId="ast_same" darkAssetId="ast_same" />);

    const imgs = screen.getAllByRole("img", { name: "Acme" });
    expect(imgs).toHaveLength(1);
    fireEvent.error(imgs[0]!);

    expect(screen.queryByRole("img")).toBeNull();
    expect(screen.getByText("A")).toBeVisible();
  });

  it("falls back from a broken light asset to the working dark asset, then to the badge if dark also fails", () => {
    render(<BrandMark label="Acme" lightAssetId="ast_light" darkAssetId="ast_dark" />);

    const initialImgs = screen.getAllByRole("img", { name: "Acme" });
    expect(initialImgs).toHaveLength(2);
    fireEvent.error(initialImgs[0]!);

    const remaining = screen.getAllByRole("img", { name: "Acme" });
    expect(remaining).toHaveLength(1);
    expect(remaining[0]).toHaveAttribute("src", "/api/v1/brand-assets/ast_dark");

    fireEvent.error(remaining[0]!);
    expect(screen.queryByRole("img")).toBeNull();
    expect(screen.getByText("A")).toBeVisible();
  });

  it("renders a newly supplied asset ID after a previous asset failed", () => {
    const { rerender } = render(
      <BrandMark label="Acme" lightAssetId="ast_broken" darkAssetId="ast_broken" />,
    );
    fireEvent.error(screen.getByRole("img", { name: "Acme" }));
    expect(screen.getByText("A")).toBeVisible();

    rerender(<BrandMark label="Acme" lightAssetId="ast_new" darkAssetId="ast_new" />);
    expect(screen.getByRole("img", { name: "Acme" })).toHaveAttribute(
      "src",
      "/api/v1/brand-assets/ast_new",
    );
  });
});
