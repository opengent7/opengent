import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { ModelKeyOnceDialog } from "~/features/model-keys/components/ModelKeyOnceDialog";

afterEach(() => vi.restoreAllMocks());

it("shows the model API key once with the gateway endpoints and copies it", async () => {
  const user = userEvent.setup();
  const token = "ogvk.mvk_01jbz3k6x8q2w5e7r9t1y3u5i7.test-only-secret";
  const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
  const onClose = vi.fn();
  render(
    <ModelKeyOnceDialog
      token={token}
      endpoints={{
        anthropic: "https://models.example.test/m/anthropic",
        chat: "https://models.example.test/m/chat/v1",
        responses: "https://models.example.test/m/responses/v1",
      }}
      onClose={onClose}
    />,
  );
  expect(screen.getByRole("textbox", { name: "Key" })).toHaveValue(token);
  expect(screen.getByRole("textbox", { name: "OpenAI Responses 地址" })).toHaveValue(
    "https://models.example.test/m/responses/v1",
  );
  await user.click(screen.getByRole("button", { name: "复制 Key" }));
  expect(copy).toHaveBeenCalledExactlyOnceWith(token);
  await user.click(screen.getByRole("button", { name: "完成" }));
  expect(onClose).toHaveBeenCalledOnce();
  expect(screen.queryByDisplayValue(token)).not.toBeInTheDocument();
});
