import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { PIIMaskingSection } from "~/features/model-gateway/components/PIIMaskingPage";
import "~/i18n";

const { getTenant, setSecurityPolicy, testPii } = vi.hoisted(() => ({
  getTenant: vi.fn(),
  setSecurityPolicy: vi.fn(),
  testPii: vi.fn(),
}));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, ...rest }: { children: ReactNode } & Record<string, unknown>) => (
    <a {...rest}>{children}</a>
  ),
  useBlocker: () => ({ status: "idle", reset: vi.fn(), proceed: vi.fn() }),
}));

vi.mock("~/api/client", () => ({
  api: {
    tenants: {
      get: getTenant,
      setSecurityPolicy,
    },
    modelGatewayPolicies: {
      testModelGatewayPiiMasking: testPii,
    },
  },
}));

function renderPage() {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <PIIMaskingSection tenant="acme" />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  getTenant.mockResolvedValue({
    id: "ten_1",
    slug: "acme",
    name: "Acme",
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      allow_direct_model_keys: true,
      break_glass_approval: "notify",
      model_gateway_pii_masking: false,
      model_gateway_pii_config: {
        emails: true,
        phones: true,
        ips: true,
        secrets: true,
        credit_cards: true,
        national_ids: true,
        custom_terms: ["ProjectOmega"],
        allowlist_terms: ["safe@example.com"],
      },
    },
  });
  setSecurityPolicy.mockResolvedValue({});
  testPii.mockResolvedValue({
    masked_text: "Reach __OG_PII_EMAIL_1234567890ab__ about __OG_PII_CUSTOM_abcdef123456__",
    replacement_count: 2,
    categories_hit: ["emails", "phones", "secrets", "custom_terms"],
  });
});

afterEach(() => {
  cleanup();
});

describe("PIIMaskingPage", () => {
  it("loads tenant PII config, adds a custom term, runs live dry-test, and saves", async () => {
    renderPage();

    expect(await screen.findByText("ProjectOmega")).toBeInTheDocument();
    expect(screen.getByText("safe@example.com")).toBeInTheDocument();

    const customInput = screen.getByPlaceholderText(/输入词条|Enter a literal term/);
    fireEvent.change(customInput, { target: { value: "SecretPhoenix" } });
    fireEvent.keyDown(customInput, { key: "Enter" });
    expect(screen.getByText("SecretPhoenix")).toBeInTheDocument();

    const sampleInput = screen.getByPlaceholderText(/alice@example.com/);
    fireEvent.change(sampleInput, {
      target: { value: "Reach alice@example.com about SecretPhoenix" },
    });
    const runBtn = screen.getByRole("button", { name: /运行试测|Run dry test/ });
    fireEvent.click(runBtn);

    await waitFor(() => {
      expect(testPii).toHaveBeenCalledTimes(1);
    });
    expect(testPii.mock.calls[0]?.[0]?.body?.config?.custom_terms).toEqual([
      "ProjectOmega",
      "SecretPhoenix",
    ]);
    expect(await screen.findByText(/__OG_PII_CUSTOM_abcdef123456__/)).toBeInTheDocument();
    expect(screen.queryByText("emails")).not.toBeInTheDocument();
    expect(screen.queryByText("custom_terms")).not.toBeInTheDocument();
    expect(screen.getByText(/^(自定义脱敏词|Custom terms)$/)).toBeInTheDocument();

    const saveBtn = screen.getByRole("button", { name: /保存|Save/ });
    fireEvent.click(saveBtn);
    await waitFor(() => {
      expect(setSecurityPolicy).toHaveBeenCalledTimes(1);
    });
    expect(
      setSecurityPolicy.mock.calls[0]?.[0]?.body?.model_gateway_pii_config?.custom_terms,
    ).toEqual(["ProjectOmega", "SecretPhoenix"]);
  });

  it("defaults IP masking to off when model_gateway_pii_config is omitted", async () => {
    getTenant.mockResolvedValueOnce({
      id: "ten_1",
      slug: "acme",
      name: "Acme",
      security_policy: {
        min_sandbox_level: "standard",
        allow_member_capabilities: true,
        allow_direct_model_keys: true,
        break_glass_approval: "notify",
        model_gateway_pii_masking: false,
      },
    });

    renderPage();

    const customInput = await screen.findByPlaceholderText(/输入词条|Enter a literal term/);
    fireEvent.change(customInput, { target: { value: "AcmeInternal" } });
    fireEvent.keyDown(customInput, { key: "Enter" });

    const saveBtn = screen.getByRole("button", { name: /保存|Save/ });
    fireEvent.click(saveBtn);
    await waitFor(() => {
      expect(setSecurityPolicy).toHaveBeenCalledTimes(1);
    });
    const savedCfg = setSecurityPolicy.mock.calls[0]?.[0]?.body?.model_gateway_pii_config;
    expect(savedCfg?.ips).toBe(false);
    expect(savedCfg?.emails).toBe(true);
    expect(savedCfg?.custom_terms).toEqual(["AcmeInternal"]);
  });

  it("auto-commits typed draft terms on Save, supports comma/newline bulk paste, and shows master-off annotation", async () => {
    renderPage();

    expect(await screen.findByTestId("pii-master-off-note")).toBeVisible();
    expect(screen.getByText(/按当前页面中的草稿规则进行试测/)).toBeVisible();

    const customInput = screen.getByPlaceholderText(/输入词条|Enter a literal term/);
    fireEvent.paste(customInput, {
      clipboardData: { getData: () => "AlphaCode, BetaCode\nGammaCode" },
    });
    expect(screen.getByText("AlphaCode")).toBeInTheDocument();
    expect(screen.getByText("BetaCode")).toBeInTheDocument();
    expect(screen.getByText("GammaCode")).toBeInTheDocument();

    const allowInput = screen.getByPlaceholderText(/输入免脱敏词条|Enter an allowlisted term/);
    fireEvent.change(allowInput, { target: { value: "demo@example.com" } });

    const saveBtn = screen.getByRole("button", { name: /保存|Save/ });
    expect(saveBtn).toBeEnabled();
    fireEvent.click(saveBtn);
    await waitFor(() => expect(setSecurityPolicy).toHaveBeenCalledTimes(1));
    expect(
      setSecurityPolicy.mock.calls[0]?.[0]?.body?.model_gateway_pii_config?.custom_terms,
    ).toEqual(["ProjectOmega", "AlphaCode", "BetaCode", "GammaCode"]);
    expect(
      setSecurityPolicy.mock.calls[0]?.[0]?.body?.model_gateway_pii_config?.allowlist_terms,
    ).toEqual(["safe@example.com", "demo@example.com"]);
  });
});
