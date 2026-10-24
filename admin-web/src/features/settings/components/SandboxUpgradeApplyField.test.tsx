import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vite-plus/test";

import { SandboxUpgradeApplyField } from "~/features/settings/components/SandboxUpgradeApplyField";

it("defaults to applying after a rebuild and switches to automatic rebuilds", async () => {
  const user = userEvent.setup();
  const onChange = vi.fn();
  render(<SandboxUpgradeApplyField value={undefined} onChange={onChange} />);
  const select = screen.getByRole("combobox", { name: "沙箱目标上的升级生效方式" });
  expect(select).toHaveTextContent("重建后生效（默认）");
  await user.click(select);
  await user.click(await screen.findByRole("option", { name: "下次启动时自动重建" }));
  expect(onChange).toHaveBeenCalledWith("auto_rebuild");
});
