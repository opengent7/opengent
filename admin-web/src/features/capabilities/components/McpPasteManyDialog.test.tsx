import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { McpPasteManyDialog } from "~/features/capabilities/components/McpPasteManyDialog";
import type { ParsedMcpServer } from "~/features/capabilities/mcpPaste";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("~/features/access/useCan", () => ({
  useCan: () => false,
}));

afterEach(() => {
  vi.restoreAllMocks();
});

describe("McpPasteManyDialog", () => {
  it("imports selected servers with bounded concurrency 6 and accounts for partial failures accurately", async () => {
    const user = userEvent.setup();
    let inFlight = 0;
    let maxInFlight = 0;

    const createStdio = vi.spyOn(api.mcpServers, "create").mockImplementation(async ({ body }) => {
      inFlight += 1;
      maxInFlight = Math.max(maxInFlight, inFlight);
      await new Promise((r) => setTimeout(r, 8));
      inFlight -= 1;
      if (body.name === "srv-3") {
        throw new ApiError(409, "CONFLICT", "conflict", {}, "req_3");
      }
      if (body.name === "srv-9") {
        throw new ApiError(429, "RATE_LIMITED", "rate limited", {}, "req_9");
      }
      return { id: `mcp_${body.name}`, name: body.name } as never;
    });
    const createGateway = vi
      .spyOn(api.mcpServers, "createGateway")
      .mockImplementation(async ({ body }) => {
        inFlight += 1;
        maxInFlight = Math.max(maxInFlight, inFlight);
        await new Promise((r) => setTimeout(r, 8));
        inFlight -= 1;
        return { id: `mcp_gw_${body.name}`, name: body.name } as never;
      });

    const servers: ParsedMcpServer[] = Array.from({ length: 12 }, (_, i) =>
      i % 4 === 0
        ? {
            name: `srv-${i}`,
            kind: "remote",
            url: `https://mcp-${i}.example.com/mcp`,
          }
        : {
            name: `srv-${i}`,
            kind: "stdio",
            command: "npx",
            args: ["-y", `@acme/srv-${i}`],
          },
    );

    const onDone = vi.fn();
    renderWithQueryClient(
      <McpPasteManyDialog
        tenant="acme"
        servers={servers}
        existingNames={new Set()}
        secrets={[]}
        onClose={vi.fn()}
        onDone={onDone}
      />,
    );

    await user.click(screen.getByRole("button", { name: /12/ }));

    await waitFor(() =>
      expect(createStdio.mock.calls.length + createGateway.mock.calls.length).toBe(12),
    );
    expect(maxInFlight).toBe(6);
    expect(onDone).not.toHaveBeenCalled();

    expect(await screen.findByText(i18n.t("common:errors.codes.CONFLICT"))).toBeVisible();
    expect(await screen.findByText(i18n.t("common:errors.codes.RATE_LIMITED"))).toBeVisible();
    expect(screen.getByRole("checkbox", { name: "srv-0" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    expect(screen.getByRole("checkbox", { name: "srv-3" })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "srv-9" })).toBeChecked();
  });
});
