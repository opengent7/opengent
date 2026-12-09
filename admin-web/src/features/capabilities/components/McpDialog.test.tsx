import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { McpDialog } from "~/features/capabilities/components/McpDialog";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

describe("McpDialog unsaved draft guard", () => {
  it("closes an untouched dialog right away", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const onClose = vi.fn();
    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={onClose} />);
    await user.click(await screen.findByRole("button", { name: "取消" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("asks before discarding a typed server and only closes after confirming", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.secrets, "list").mockResolvedValue({ items: [] });
    const onClose = vi.fn();
    renderWithQueryClient(<McpDialog tenant="acme" initial={null} onClose={onClose} />);
    await user.type(await screen.findByLabelText("名称"), "linear");
    await user.keyboard("{Escape}");
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "取消" }).at(-1)!);
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByLabelText("名称")).toHaveValue("linear");

    await user.click(screen.getByRole("button", { name: "取消" }));
    await user.click(await screen.findByRole("button", { name: "放弃修改" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });
});
