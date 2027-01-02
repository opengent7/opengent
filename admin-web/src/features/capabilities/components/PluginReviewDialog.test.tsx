import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { PluginReviewDialog } from "~/features/capabilities/components/PluginReviewDialog";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => {
  vi.restoreAllMocks();
});

async function flushAnimationFrame() {
  await act(async () => {
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
  });
}

describe("PluginReviewDialog", () => {
  it("windows 1,500 domains inside portal, scrolls to and toggles the final domain, and submits selected domains", async () => {
    const user = userEvent.setup();
    const domains = Array.from({ length: 1500 }, (_, i) =>
      i === 3 ? `${"deep-subdomain-".repeat(8)}svc-3.example.com` : `svc-${i}.example.com`,
    );
    const uncovered = domains.filter((_, i) => i !== 1);
    const env = Array.from({ length: 25 }, (_, i) => `ENV_${i}`);
    const secrets = Array.from({ length: 200 }, (_, i) => ({
      id: `sec_${i}`,
      name: `secret-${i}`,
      scope: "tenant" as const,
      type: "env" as const,
      allowed_project_ids: [],
    }));
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: secrets } as never);
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: [] } as never);
    const updatePlugin = vi.spyOn(api.agentPlugins, "update").mockResolvedValue({} as never);
    const approveVersion = vi
      .spyOn(api.agentPlugins, "approveVersion")
      .mockResolvedValue({} as never);
    const onClose = vi.fn();

    renderWithQueryClient(
      <PluginReviewDialog
        tenant="acme"
        plugin={
          {
            id: "plg_1",
            name: "demo",
            current_version: 0,
            secret_refs: env.map((e, i) => ({ env_name: e, secret_id: `sec_${i}` })),
          } as never
        }
        version={
          {
            id: "ver_1",
            version: 1,
            sha256: "a".repeat(64),
            uncovered_domains: uncovered,
            manifest: {
              name: "demo",
              version: "1.0.0",
              commands: [],
              agents: [],
              skills: [],
              mcp_servers: [],
              hooks: [],
              env,
              domains,
            },
          } as never
        }
        onClose={onClose}
      />,
    );

    const dialog = await screen.findByRole("dialog");
    expect(dialog.querySelectorAll('[role="checkbox"]').length).toBeLessThan(40);
    expect(screen.queryByRole("checkbox", { name: "svc-1499.example.com" })).toBeNull();

    const firstDomain = screen.getByRole("checkbox", { name: "svc-0.example.com" });
    expect(firstDomain).toBeChecked();
    await user.click(firstDomain);
    expect(firstDomain).not.toBeChecked();

    const scroller = firstDomain.closest<HTMLDivElement>(".max-h-60")!;
    scroller.scrollTop = 1500 * 32;
    fireEvent.scroll(scroller);
    await flushAnimationFrame();

    const lastDomain = await screen.findByRole("checkbox", { name: "svc-1499.example.com" });
    expect(lastDomain).toBeChecked();
    await user.click(lastDomain);
    expect(lastDomain).not.toBeChecked();

    await user.click(screen.getByRole("button", { name: "确认并发布" }));
    await waitFor(() => expect(approveVersion).toHaveBeenCalledTimes(1));
    expect(updatePlugin).toHaveBeenCalledTimes(1);
    const allowed = approveVersion.mock.calls[0]?.[0]?.body?.allow_domains ?? [];
    expect(allowed).toHaveLength(uncovered.length - 2);
    expect(allowed).not.toContain("svc-0.example.com");
    expect(allowed).not.toContain("svc-1499.example.com");
    expect(allowed).toContain("svc-1498.example.com");
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
