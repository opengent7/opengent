import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vite-plus/test";

import { RequestBreakGlassDialog } from "~/features/breakGlass/components/RequestBreakGlassDialog";

const { create, useCreate } = vi.hoisted(() => ({ create: vi.fn(), useCreate: vi.fn() }));
vi.mock("~/features/breakGlass/api", () => ({ useCreateBreakGlassGrant: useCreate }));
vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));

beforeEach(() => {
  create.mockReset().mockResolvedValue({ id: "bkg_created" });
  useCreate.mockReset().mockReturnValue({ mutateAsync: create, isPending: false });
});

function setup(approvalMode: "notify" | "owner_approval" = "notify") {
  const onClose = vi.fn();
  render(
    <RequestBreakGlassDialog
      tenantId="tnt_test"
      instanceId="ins_test"
      approvalMode={approvalMode}
      onClose={onClose}
    />,
  );
  return {
    onClose,
    reason: screen.getByLabelText("breakGlass:fields.reason"),
    duration: screen.getByLabelText("breakGlass:request.durationLabel"),
    submit: screen.getByRole("button", { name: "breakGlass:actions.request" }),
  };
}

it.each([
  ["empty", ""],
  ["short", "Too short"],
  ["whitespace only", "           "],
  ["short after trimming", "     short     "],
  ["longer than 500 characters", "a".repeat(501)],
])("rejects a %s reason before requesting access", async (_name, value) => {
  const user = userEvent.setup();
  const { reason, submit, onClose } = setup();
  fireEvent.change(reason, { target: { value } });
  await user.click(submit);
  expect(await screen.findByText("breakGlass:request.reasonInvalid")).toBeVisible();
  expect(reason).toHaveAttribute("aria-invalid", "true");
  expect(create).not.toHaveBeenCalled();
  expect(onClose).not.toHaveBeenCalled();
});

it.each(["14", "241", "60.5", ""])("rejects invalid duration %s", async (value) => {
  const user = userEvent.setup();
  const { reason, duration, submit } = setup();
  fireEvent.change(reason, { target: { value: "Investigate an incident" } });
  fireEvent.change(duration, { target: { value } });
  await user.click(submit);
  expect(await screen.findByText("breakGlass:request.durationInvalid")).toBeVisible();
  expect(duration).toHaveAttribute("aria-invalid", "true");
  expect(create).not.toHaveBeenCalled();
});

it("defaults to 60 minutes without filesystem access and trims the submitted reason", async () => {
  const user = userEvent.setup();
  const { reason, duration, submit, onClose } = setup();
  expect(duration).toHaveValue(60);
  expect(
    screen.getByRole("checkbox", { name: "breakGlass:request.includeFiles" }),
  ).not.toBeChecked();
  expect(screen.getByText(/breakGlass:request.notify/)).toBeVisible();
  fireEvent.change(reason, { target: { value: "  Investigate an incident  " } });
  await user.click(submit);
  await waitFor(() =>
    expect(create).toHaveBeenCalledExactlyOnceWith({
      reason: "Investigate an incident",
      duration_minutes: 60,
      include_filesystem: false,
    }),
  );
  expect(useCreate).toHaveBeenCalledWith("tnt_test", "ins_test");
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
});

it.each([15, 240])("accepts duration boundary %s and optional read-only files", async (value) => {
  const user = userEvent.setup();
  const { reason, duration, submit } = setup("owner_approval");
  expect(screen.getByText(/breakGlass:request.ownerApproval/)).toBeVisible();
  fireEvent.change(reason, { target: { value: "Investigate an incident" } });
  fireEvent.change(duration, { target: { value: String(value) } });
  await user.click(screen.getByRole("checkbox", { name: "breakGlass:request.includeFiles" }));
  await user.click(submit);
  await waitFor(() =>
    expect(create).toHaveBeenCalledWith({
      reason: "Investigate an incident",
      duration_minutes: value,
      include_filesystem: true,
    }),
  );
});

it.each([10, 500])("accepts %s Unicode codepoints in a reason", async (length) => {
  const user = userEvent.setup();
  const { reason, submit } = setup();
  const value = "😀".repeat(length);
  fireEvent.change(reason, { target: { value } });
  await user.click(submit);
  await waitFor(() =>
    expect(create).toHaveBeenCalledWith(expect.objectContaining({ reason: value })),
  );
});

it("prevents edits, duplicate submission and dismissal while a request is pending", async () => {
  const user = userEvent.setup();
  let finish = () => {};
  create.mockImplementation(
    () =>
      new Promise<void>((resolve) => {
        finish = resolve;
      }),
  );
  const { reason, duration, submit, onClose } = setup();
  expect(reason).toHaveAttribute("aria-required", "true");
  expect(duration).toHaveAttribute("aria-required", "true");
  fireEvent.change(reason, { target: { value: "Investigate an incident" } });
  await user.click(submit);
  await waitFor(() => expect(create).toHaveBeenCalledOnce());
  expect(reason).toBeDisabled();
  expect(duration).toBeDisabled();
  expect(screen.getByRole("checkbox", { name: "breakGlass:request.includeFiles" })).toHaveAttribute(
    "aria-disabled",
    "true",
  );
  expect(screen.getByRole("button", { name: "common:actions.cancel" })).toBeDisabled();
  expect(submit).toBeDisabled();
  await user.click(submit);
  await user.keyboard("{Escape}");
  expect(onClose).not.toHaveBeenCalled();
  expect(screen.getByRole("dialog")).toBeVisible();
  expect(create).toHaveBeenCalledOnce();
  finish();
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
});
