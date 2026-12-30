import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vite-plus/test";

import type { GatewayAccount } from "~/features/model-gateway/api";
import {
  ProviderAccountsSection,
  type ProviderRebindAccountsState,
} from "~/features/model-gateway/components/ProviderAccountsSection";
import type {
  ProviderAccountsController,
  ProviderDraftAccount,
} from "~/features/model-gateway/useProviderAccounts";

function makeAccount(idx: number, overrides: Partial<GatewayAccount> = {}): GatewayAccount {
  return {
    id: `mga_${idx}`,
    provider_id: "mgw_1",
    external_account_ref: "",
    account_label: `Account ${String(idx).padStart(3, "0")}`,
    auth_kind: "api_key",
    credential_last4: String(1000 + idx).slice(-4),
    status: "active",
    limits: {},
    created_at: "2026-12-05T08:00:00Z",
    updated_at: "2026-12-05T08:00:00Z",
    ...overrides,
  };
}

function makeDraft(
  idx: number,
  overrides: Partial<ProviderDraftAccount> = {},
): ProviderDraftAccount {
  return {
    tempId: `tmp_${idx}`,
    label: `Key ${idx + 1}`,
    apiKey: "",
    maxConcurrency: "",
    maxRpm: "",
    ...overrides,
  };
}

function makeController(
  overrides: Partial<ProviderAccountsController> = {},
): ProviderAccountsController {
  return {
    existingAccounts: [],
    draftAccounts: [makeDraft(0)],
    firstDraftKey: "",
    hasDraftKey: false,
    clearDraftKeysUi: vi.fn(),
    resetDraftAccounts: vi.fn(),
    buildCreateAccountsPayload: vi.fn(),
    addAccountPending: false,
    rotatingAccountId: null,
    rotateKeyValue: "",
    rotatePending: false,
    onToggleAccountStatus: vi.fn(),
    onToggleRotate: vi.fn(),
    onRotateKeyValueChange: vi.fn(),
    onSaveRotateKey: vi.fn(),
    onCancelRotate: vi.fn(),
    editingLimitsId: null,
    editLabelValue: "",
    editConcValue: "",
    editRpmValue: "",
    saveLimitsPending: false,
    onToggleEditLimits: vi.fn(),
    onEditLabelValueChange: vi.fn(),
    onEditConcValueChange: vi.fn(),
    onEditRpmValueChange: vi.fn(),
    onSaveLimits: vi.fn(),
    deletingAccount: null,
    deleteAccountError: null,
    onRequestDeleteAccount: vi.fn(),
    onDismissDeleteAccount: vi.fn(),
    onConfirmDeleteAccount: vi.fn(),
    addingAccount: false,
    onStartAddAccount: vi.fn(),
    newAccLabel: "",
    newAccKey: "",
    newAccConc: "",
    newAccRpm: "",
    onNewAccLabelChange: vi.fn(),
    onNewAccKeyChange: vi.fn(),
    onNewAccConcChange: vi.fn(),
    onNewAccRpmChange: vi.fn(),
    onCancelAddAccount: vi.fn(),
    onSubmitAddAccount: vi.fn(),
    showCreateLimits: false,
    onToggleCreateLimits: vi.fn(),
    onDraftLabelChange: vi.fn(),
    onDraftKeyChange: vi.fn(),
    onDraftConcChange: vi.fn(),
    onDraftRpmChange: vi.fn(),
    onRemoveDraftAccount: vi.fn(),
    onAddDraftAccount: vi.fn(),
    ...overrides,
  } as unknown as ProviderAccountsController;
}

describe("ProviderAccountsSection", () => {
  it("supports edit, rotate, label/limits edit, and delete actions without virtualization at or below 40 accounts", async () => {
    const user = userEvent.setup();
    const accounts = Array.from({ length: 3 }, (_, i) => makeAccount(i));
    const ctrl = makeController({
      existingAccounts: accounts,
      rotatingAccountId: "mga_0",
      rotateKeyValue: "sk-rotated-1234",
      editingLimitsId: "mga_1",
      editLabelValue: "Renamed 1",
      editConcValue: "8",
      editRpmValue: "120",
    });

    render(<ProviderAccountsSection editing savePending={false} accounts={ctrl} />);

    expect(screen.queryByTestId("existing-accounts-scroller")).not.toBeInTheDocument();
    expect(screen.getByText("Account 000")).toBeInTheDocument();
    expect(screen.getByText("Account 001")).toBeInTheDocument();
    expect(screen.getByText("Account 002")).toBeInTheDocument();

    const saveButtons = screen.getAllByRole("button", { name: "保存" });
    await user.click(saveButtons[0]!);
    expect(ctrl.onSaveRotateKey).toHaveBeenCalledWith("mga_0", "sk-rotated-1234");

    await user.click(saveButtons[1]!);
    expect(ctrl.onSaveLimits).toHaveBeenCalledWith({
      accountId: "mga_1",
      label: "Renamed 1",
      conc: "8",
      rpm: "120",
    });

    const deleteButtons = screen.getAllByRole("button", { name: "删除" });
    await user.click(deleteButtons[2]!);
    expect(ctrl.onRequestDeleteAccount).toHaveBeenCalledWith(accounts[2]);
  });

  it("virtualizes edit accounts above 40 rows and pins rotating and editing-limits rows across scroll boundaries", async () => {
    const accounts = Array.from({ length: 120 }, (_, i) => makeAccount(i));
    const ctrl = makeController({
      existingAccounts: accounts,
      rotatingAccountId: "mga_0",
      rotateKeyValue: "sk-pinned-top",
      editingLimitsId: "mga_119",
      editLabelValue: "Pinned Bottom",
    });

    render(<ProviderAccountsSection editing savePending={false} accounts={ctrl} />);

    const scroller = screen.getByTestId("existing-accounts-scroller");
    expect(scroller.className).toContain("max-h-96");
    expect(scroller.querySelectorAll("[data-account-id]").length).toBeLessThan(35);

    expect(screen.getByText("Account 000")).toBeInTheDocument();
    expect(screen.getByText("Account 119")).toBeInTheDocument();
    expect(screen.getByDisplayValue("Pinned Bottom")).toBeInTheDocument();
    expect(screen.queryByText("Account 060")).not.toBeInTheDocument();

    scroller.scrollTop = 48 * 60;
    fireEvent.scroll(scroller);

    await waitFor(() => expect(screen.getByText("Account 060")).toBeInTheDocument());
    const pinnedAbove = screen.getByTestId("existing-accounts-pinned-above");
    const pinnedBelow = screen.getByTestId("existing-accounts-pinned-below");
    expect(pinnedAbove.querySelector('[data-account-id="mga_0"]')).toHaveAttribute(
      "data-pinned",
      "true",
    );
    expect(pinnedBelow.querySelector('[data-account-id="mga_119"]')).toHaveAttribute(
      "data-pinned",
      "true",
    );
    expect(scroller.querySelector('[data-account-id="mga_0"]')).toBeNull();
    expect(scroller.querySelector('[data-account-id="mga_119"]')).toBeNull();
    expect(screen.getByDisplayValue("sk-pinned-top")).toBeInTheDocument();
    expect(screen.getByDisplayValue("Pinned Bottom")).toBeInTheDocument();
  });

  it("stacks simultaneous rotating and editing-limits rows above the viewport without overlapping sticky classes", async () => {
    const user = userEvent.setup();
    const accounts = Array.from({ length: 120 }, (_, i) => makeAccount(i));
    const ctrl = makeController({
      existingAccounts: accounts,
      rotatingAccountId: "mga_0",
      rotateKeyValue: "sk-dual-rotate-0",
      editingLimitsId: "mga_1",
      editLabelValue: "Dual Edit 1",
      editConcValue: "12",
      editRpmValue: "240",
    });

    render(<ProviderAccountsSection editing savePending={false} accounts={ctrl} />);

    const scroller = screen.getByTestId("existing-accounts-scroller");
    scroller.scrollTop = 48 * 60;
    fireEvent.scroll(scroller);

    await waitFor(() => expect(screen.getByText("Account 060")).toBeInTheDocument());
    const pinnedAbove = screen.getByTestId("existing-accounts-pinned-above");
    const row0 = pinnedAbove.querySelector('[data-account-id="mga_0"]') as HTMLElement;
    const row1 = pinnedAbove.querySelector('[data-account-id="mga_1"]') as HTMLElement;
    expect(row0).toBeInTheDocument();
    expect(row1).toBeInTheDocument();
    expect(row0.className).not.toContain("sticky");
    expect(row1.className).not.toContain("sticky");
    expect(scroller.querySelector('[data-account-id="mga_0"]')).toBeNull();
    expect(scroller.querySelector('[data-account-id="mga_1"]')).toBeNull();

    const saveButtons = screen.getAllByRole("button", { name: "保存" });
    expect(saveButtons).toHaveLength(2);
    await user.click(saveButtons[0]!);
    expect(ctrl.onSaveRotateKey).toHaveBeenCalledWith("mga_0", "sk-dual-rotate-0");
    await user.click(saveButtons[1]!);
    expect(ctrl.onSaveLimits).toHaveBeenCalledWith({
      accountId: "mga_1",
      label: "Dual Edit 1",
      conc: "12",
      rpm: "240",
    });
  });

  it("virtualizes rebind accounts above 40 rows and forwards rebind key edits and OAuth hints", async () => {
    const existingAccounts = Array.from({ length: 60 }, (_, i) =>
      makeAccount(i, i === 0 ? { auth_kind: "oauth_subscription" } : {}),
    );
    const onAccountKeyChange = vi.fn();
    const rebind: ProviderRebindAccountsState = {
      active: true,
      accountKeys: { mga_1: "sk-rebound" },
      extraAccounts: [
        {
          id: "extra_1",
          account_label: "Extra Rebind Key",
          credential_last4: "9999",
          auth_kind: "api_key",
        },
      ],
      showDraftRows: false,
      onAccountKeyChange,
      onAddDraftRow: vi.fn(),
      onRemoveDraftRow: vi.fn(),
    };
    const ctrl = makeController({ existingAccounts });

    render(<ProviderAccountsSection editing savePending={false} accounts={ctrl} rebind={rebind} />);

    const scroller = screen.getByTestId("rebind-accounts-scroller");
    expect(scroller.className).toContain("max-h-96");
    expect(screen.getByDisplayValue("sk-rebound")).toBeInTheDocument();
    expect(screen.queryByLabelText("Extra Rebind Key")).not.toBeInTheDocument();

    fireEvent.change(screen.getByLabelText("Account 001"), { target: { value: "sk-rebound-2" } });
    expect(onAccountKeyChange).toHaveBeenCalledWith("mga_1", "sk-rebound-2");

    scroller.scrollTop = 48 * 55;
    fireEvent.scroll(scroller);

    await waitFor(() => expect(screen.getByLabelText("Extra Rebind Key")).toBeInTheDocument());
  });

  it("virtualizes draft accounts above 40 rows and preserves multiline bulk paste behavior", async () => {
    const draftAccounts = Array.from({ length: 75 }, (_, i) => makeDraft(i));
    const ctrl = makeController({ draftAccounts });

    render(<ProviderAccountsSection editing={false} savePending={false} accounts={ctrl} />);

    const scroller = screen.getByTestId("draft-accounts-scroller");
    expect(scroller.className).toContain("max-h-96");
    expect(screen.getByLabelText("API Key 1")).toBeInTheDocument();
    expect(screen.queryByLabelText("API Key 75")).not.toBeInTheDocument();

    const firstInput = screen.getByLabelText("API Key 1");
    fireEvent.paste(firstInput, {
      clipboardData: {
        getData: () => "sk-line-1\nsk-line-2",
      },
    });
    expect(ctrl.onDraftKeyChange).toHaveBeenCalledWith("tmp_0", "sk-line-1\nsk-line-2");

    scroller.scrollTop = 48 * 70;
    fireEvent.scroll(scroller);

    await waitFor(() => expect(screen.getByLabelText("API Key 75")).toBeInTheDocument());
  });
});
