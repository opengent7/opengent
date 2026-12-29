import { readFileSync } from "node:fs";
import path from "node:path";

import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vite-plus/test";

import { Badge } from "~/components/ui/badge";
import { Checkbox } from "~/components/ui/checkbox";
import { Table, TableBody, TableCell, TableRow } from "~/components/ui/table";

describe("Table, Badge, Checkbox, and row-click-cue paint storm guards", () => {
  it("keeps TableRow hover and selection styling instant without transition-colors", () => {
    const { container } = render(
      <Table>
        <TableBody>
          <TableRow>
            <TableCell>Row 1</TableCell>
          </TableRow>
        </TableBody>
      </Table>,
    );

    const row = container.querySelector('[data-slot="table-row"]')!;
    expect(row.className).toContain("hover:bg-muted/40");
    expect(row.className).toContain("data-[state=selected]:bg-muted");
    expect(row.className).not.toMatch(/\btransition-(colors|all)\b/);
  });

  it("renders Badge without transition-all while preserving focus ring classes", () => {
    const { container } = render(<Badge variant="outline">Running</Badge>);
    const badge = container.querySelector('[data-slot="badge"]')!;
    expect(badge.className).not.toMatch(/\btransition-(all|colors)\b/);
    expect(badge.className).toContain("focus-visible:ring-[3px]");
  });

  it("renders Checkbox without transition-colors and toggles checked state cleanly", async () => {
    const user = userEvent.setup();
    render(<Checkbox aria-label="Select row" />);
    const checkbox = screen.getByRole("checkbox", { name: "Select row" });
    expect(checkbox.className).not.toMatch(/\btransition-(colors|all)\b|duration-150/);
    expect(checkbox.className).toContain("focus-visible:outline-2");
    expect(checkbox).not.toBeChecked();
    await user.click(checkbox);
    expect(checkbox).toBeChecked();
  });

  it("disables row-click-cue CSS transitions inside table rows in src/index.css", () => {
    const css = readFileSync(path.resolve(process.cwd(), "src/index.css"), "utf8");
    expect(css).toMatch(
      /\[data-slot="table-row"\]\s+\[data-slot="row-click-cue"\]\s*\{\s*transition:\s*none;\s*\}/,
    );
  });
});
