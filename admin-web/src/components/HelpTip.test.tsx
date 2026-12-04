import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it } from "vite-plus/test";

import { HelpTip } from "~/components/HelpTip";

it("reveals help content when clicked", async () => {
  const user = userEvent.setup();
  render(<HelpTip content="详细说明内容" />);
  expect(screen.queryByText("详细说明内容")).not.toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "查看说明" }));
  expect(await screen.findByText("详细说明内容")).toBeVisible();
});

it("supports custom accessible label", async () => {
  const user = userEvent.setup();
  render(<HelpTip label="自动测试说明" content="每 6 小时自动测试" />);
  await user.click(screen.getByRole("button", { name: "自动测试说明" }));
  expect(await screen.findByText("每 6 小时自动测试")).toBeVisible();
});
