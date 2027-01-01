import { OpenGentApiError, type components } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { PlatformProviderPolicyCard } from "~/features/platform/components/PlatformProviderPolicyCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

type PlatformProviderPolicy = components["schemas"]["PlatformProviderPolicy"];
type ProviderDefinition = components["schemas"]["ProviderDefinition"];

const DEFINITIONS: ProviderDefinition[] = [
  {
    driver: "claudeAgent",
    display_name: "Claude Code",
    category: "gateway",
    agent_key: "claude-code",
    supported_protocols: ["anthropic"],
    default_protocol: "anthropic",
    preinstalled_by_default: true,
    default_enabled: true,
    lock_fields: [],
    supports_personal_login: true,
    personal_login_egress_domains: ["api.anthropic.com", "claude.ai"],
  },
  {
    driver: "antigravity",
    display_name: "Antigravity",
    category: "hybrid",
    agent_key: "antigravity",
    supported_protocols: [],
    preinstalled_by_default: true,
    default_enabled: false,
    lock_fields: [],
    supports_personal_login: true,
    personal_login_egress_domains: ["oauth2.googleapis.com", "cloudcode-pa.googleapis.com"],
  },
  {
    driver: "acpRegistry",
    display_name: "ACP Registry",
    category: "acp",
    supported_protocols: ["chat"],
    default_protocol: "chat",
    preinstalled_by_default: false,
    default_enabled: false,
    lock_fields: [],
    supports_personal_login: false,
  },
  {
    driver: "cursor",
    display_name: "Cursor",
    category: "account_only",
    supported_protocols: [],
    preinstalled_by_default: false,
    default_enabled: false,
    lock_fields: [],
    supports_personal_login: true,
    personal_login_egress_domains: ["api2.cursor.sh"],
  },
];

function mockPlatformPolicy(
  policy: PlatformProviderPolicy = {
    allow_personal_provider_login: false,
    allowed_personal_login_drivers: [],
  },
  definitions: ProviderDefinition[] = DEFINITIONS,
) {
  const getPolicy = vi.spyOn(api.platform, "getProviderPolicy").mockResolvedValue(policy);
  vi.spyOn(api.providers, "listDefinitions").mockResolvedValue({ items: definitions });
  return { getPolicy };
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("PlatformProviderPolicyCard", () => {
  it("hides drivers when off, prevents saving ON with 0 drivers, supports select-all/clear, and saves changes", async () => {
    const user = userEvent.setup();
    let currentPolicy: PlatformProviderPolicy = {
      allow_personal_provider_login: false,
      allowed_personal_login_drivers: [],
    };
    const getPolicy = vi
      .spyOn(api.platform, "getProviderPolicy")
      .mockImplementation(async () => currentPolicy);
    vi.spyOn(api.providers, "listDefinitions").mockResolvedValue({
      items: [
        ...DEFINITIONS,
        {
          ...DEFINITIONS[2]!,
          supports_personal_login: true,
        },
      ],
    });
    const update = vi.spyOn(api.platform, "updateProviderPolicy").mockImplementation((async (opts: {
      body: components["schemas"]["UpdatePlatformProviderPolicyRequest"];
    }) => {
      currentPolicy = {
        allow_personal_provider_login: opts.body.allow_personal_provider_login ?? false,
        allowed_personal_login_drivers: opts.body.allowed_personal_login_drivers ?? [],
      };
      return currentPolicy;
    }) as unknown as typeof api.platform.updateProviderPolicy);

    renderWithQueryClient(<PlatformProviderPolicyCard />);

    expect(await screen.findByTestId("platform-provider-policy-warning")).toBeVisible();
    expect(screen.queryByTestId("platform-driver-option-claudeAgent")).toBeNull();

    const masterSwitch = screen.getByRole("switch", {
      name: i18n.t("platform:providerPolicy.masterSwitch"),
    });
    expect(masterSwitch).not.toBeChecked();

    const saveBtn = screen.getByRole("button", { name: i18n.t("common:actions.save") });
    expect(saveBtn).toBeDisabled();

    await user.click(masterSwitch);
    expect(screen.getByTestId("platform-driver-option-claudeAgent")).toBeVisible();
    expect(screen.getByTestId("platform-driver-option-antigravity")).toBeVisible();
    expect(screen.getByTestId("platform-driver-option-cursor")).toBeVisible();
    expect(screen.queryByTestId("platform-driver-option-acpRegistry")).toBeNull();
    expect(
      screen.getByText(i18n.t("platform:providerPolicy.noDriversSelectedError")),
    ).toBeVisible();
    expect(saveBtn).toBeDisabled();

    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:providerPolicy.selectAll") }),
    );
    expect(saveBtn).toBeEnabled();
    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:providerPolicy.clearAll") }),
    );
    expect(saveBtn).toBeDisabled();

    const agyRow = screen.getByTestId("platform-driver-option-antigravity");
    expect(within(agyRow).getByText("Antigravity")).toBeVisible();
    expect(agyRow).toHaveTextContent("oauth2.googleapis.com, cloudcode-pa.googleapis.com");
    await user.click(within(agyRow).getByRole("checkbox"));
    expect(saveBtn).toBeEnabled();

    const callsBefore = getPolicy.mock.calls.length;
    await user.click(saveBtn);

    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        body: {
          allow_personal_provider_login: true,
          allowed_personal_login_drivers: ["antigravity"],
        },
      }),
    );
    await waitFor(() => expect(getPolicy.mock.calls.length).toBeGreaterThan(callsBefore));
  });

  it("requires confirmation before disabling an active personal login policy", async () => {
    const user = userEvent.setup();
    mockPlatformPolicy({
      allow_personal_provider_login: true,
      allowed_personal_login_drivers: ["antigravity"],
    });
    const update = vi.spyOn(api.platform, "updateProviderPolicy").mockResolvedValue({
      allow_personal_provider_login: false,
      allowed_personal_login_drivers: ["antigravity"],
    });

    renderWithQueryClient(<PlatformProviderPolicyCard />);
    await user.click(
      await screen.findByRole("switch", {
        name: i18n.t("platform:providerPolicy.masterSwitch"),
      }),
    );
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    expect(update).not.toHaveBeenCalled();

    const dialog = await screen.findByRole("alertdialog");
    await user.click(
      within(dialog).getByRole("button", {
        name: i18n.t("platform:providerPolicy.confirmDisable"),
      }),
    );
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        body: {
          allow_personal_provider_login: false,
          allowed_personal_login_drivers: ["antigravity"],
        },
      }),
    );
  });

  it("displays an error alert when saving platform provider policy fails", async () => {
    const user = userEvent.setup();
    mockPlatformPolicy();
    vi.spyOn(api.platform, "updateProviderPolicy").mockRejectedValue(
      new OpenGentApiError(403, "PERMISSION_DENIED", "permission denied"),
    );

    renderWithQueryClient(<PlatformProviderPolicyCard />);

    const masterSwitch = await screen.findByRole("switch", {
      name: i18n.t("platform:providerPolicy.masterSwitch"),
    });
    await user.click(masterSwitch);
    await user.click(
      within(screen.getByTestId("platform-driver-option-antigravity")).getByRole("checkbox"),
    );
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    expect(await screen.findByText(i18n.t("common:errors.codes.PERMISSION_DENIED"))).toBeVisible();
  });
});
