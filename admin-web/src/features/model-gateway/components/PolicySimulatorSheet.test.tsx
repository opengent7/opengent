import type { components } from "@opengent/sdk";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { RouteGroup } from "~/features/model-gateway/api";
import { PolicySimulatorSheet } from "~/features/model-gateway/components/PolicySimulatorSheet";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

const renderCounts = vi.hoisted(() => ({
  searchPicker: 0,
  optionSelect: 0,
}));

vi.mock("~/components/SearchPicker", async (importOriginal) => {
  const actual = await importOriginal<typeof import("~/components/SearchPicker")>();
  return {
    ...actual,
    SearchPicker: (props: Parameters<typeof actual.SearchPicker>[0]) => {
      renderCounts.searchPicker += 1;
      return actual.SearchPicker(props);
    },
  };
});

vi.mock("~/features/config/components/OptionSelect", async (importOriginal) => {
  const actual = await importOriginal<typeof import("~/features/config/components/OptionSelect")>();
  return {
    ...actual,
    OptionSelect: (props: Parameters<typeof actual.OptionSelect>[0]) => {
      renderCounts.optionSelect += 1;
      return actual.OptionSelect(props);
    },
  };
});

type Project = components["schemas"]["Project"];

function makeProjects(n: number): Project[] {
  return Array.from({ length: n }, (_, i) => ({
    id: `prj_${String(i).padStart(4, "0")}`,
    slug: `proj-${i}`,
    name: `Project ${i}`,
    description: "",
    status: "active" as const,
    member_count: 1,
    instance_count: 0,
    created_at: "2026-01-01T00:00:00Z",
  }));
}

function makeRouteGroups(n: number): RouteGroup[] {
  return Array.from({ length: n }, (_, i) => ({
    id: `mrg_${String(i).padStart(4, "0")}`,
    tenant_id: "tnt_acme",
    name: `Route Group ${i}`,
    model_slug: `model-slug-${String(i).padStart(3, "0")}`,
    strategy: "order",
    status: "active",
    allowed_project_ids: [],
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  })) as unknown as RouteGroup[];
}

const origResizeObserver = globalThis.ResizeObserver;
const origScrollIntoView = Element.prototype.scrollIntoView;

beforeEach(() => {
  renderCounts.searchPicker = 0;
  renderCounts.optionSelect = 0;
  if (!globalThis.ResizeObserver) {
    globalThis.ResizeObserver = class ResizeObserver {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
  Element.prototype.scrollIntoView = vi.fn();
});

afterEach(() => {
  vi.restoreAllMocks();
  globalThis.ResizeObserver = origResizeObserver;
  Element.prototype.scrollIntoView = origScrollIntoView;
});

describe("PolicySimulatorSheet capped quick-picks and render isolation", () => {
  it("caps 300 projects + 200 routeGroups quick-pick chips, isolates typing with 0 picker re-renders, and lets users pick item #299 via Show more", async () => {
    const user = userEvent.setup();
    const projects = makeProjects(300);
    const routeGroups = makeRouteGroups(200);

    renderWithQueryClient(
      <PolicySimulatorSheet
        tenant="acme"
        canManage={false}
        projects={projects}
        routeGroups={routeGroups}
        onClose={vi.fn()}
      />,
    );

    const modelInput = await screen.findByLabelText(
      i18n.t("modelGateway:policies.simulator.modelSlug"),
    );
    const promptInput = screen.getByLabelText(i18n.t("modelGateway:policies.simulator.promptText"));

    expect(screen.getAllByRole("button").length).toBeLessThan(40);
    expect(screen.getByRole("button", { name: "Project 0" })).toBeVisible();
    expect(screen.queryByRole("button", { name: "Project 299" })).toBeNull();

    const searchPickerAfterMount = renderCounts.searchPicker;
    const optionSelectAfterMount = renderCounts.optionSelect;

    let val = "claude";
    for (const ch of "abcdefghij") {
      val += ch;
      fireEvent.change(modelInput, { target: { value: val } });
    }
    let prompt = "";
    for (const ch of "hello world") {
      prompt += ch;
      fireEvent.change(promptInput, { target: { value: prompt } });
    }

    expect(renderCounts.searchPicker).toBe(searchPickerAfterMount);
    expect(renderCounts.optionSelect).toBe(optionSelectAfterMount);

    const showMoreProject = screen.getByRole("combobox", {
      name: `${i18n.t("modelGateway:policies.simulator.projectQuickPick")} (${i18n.t("common:actions.showMore")})`,
    });
    await user.click(showMoreProject);
    const searchInput = await screen.findByPlaceholderText(
      i18n.t("common:search.placeholderGeneric"),
    );
    await fillInput(user, searchInput, "Project 299");
    await user.click(await screen.findByText("Project 299"));

    expect(screen.getByLabelText(i18n.t("modelGateway:policies.simulator.projectId"))).toHaveValue(
      "prj_0299",
    );
  });

  it("isolates OptionSelects when canManage=true and updates modelSlug via O(1) routeGroup map", async () => {
    const user = userEvent.setup();
    const projects = makeProjects(100);
    const routeGroups = makeRouteGroups(80);

    renderWithQueryClient(
      <PolicySimulatorSheet
        tenant="acme"
        canManage
        projects={projects}
        routeGroups={routeGroups}
        onClose={vi.fn()}
      />,
    );

    const promptInput = await screen.findByLabelText(
      i18n.t("modelGateway:policies.simulator.promptText"),
    );
    const optionSelectAfterMount = renderCounts.optionSelect;
    const searchPickerAfterMount = renderCounts.searchPicker;

    let prompt = "";
    for (const ch of "simulate test") {
      prompt += ch;
      fireEvent.change(promptInput, { target: { value: prompt } });
    }

    expect(renderCounts.optionSelect).toBe(optionSelectAfterMount);
    expect(renderCounts.searchPicker).toBe(searchPickerAfterMount);

    const routeGroupSelect = screen.getByRole("combobox", {
      name: i18n.t("modelGateway:policies.simulator.routeGroupId"),
    });
    await user.click(routeGroupSelect);
    const searchInput = await screen.findByPlaceholderText(
      i18n.t("common:search.placeholderGeneric"),
    );
    await fillInput(user, searchInput, "Route Group 79");
    await user.click(await screen.findByText("Route Group 79"));

    expect(screen.getByLabelText(i18n.t("modelGateway:policies.simulator.modelSlug"))).toHaveValue(
      "model-slug-079",
    );
  });

  it("virtualizes 1,500 simulation candidates and matched policies with shrink-0 spacers and defers picker fetches", async () => {
    const user = userEvent.setup();
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: makeProjects(3),
    } as never);
    const listRouteGroups = vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: makeRouteGroups(3),
    } as never);
    vi.spyOn(api.modelGatewayPolicies, "simulateModelGatewayRouting").mockResolvedValue({
      content_routing_enabled: false,
      policy_stage: {
        content_inspection_enabled: false,
        skipped_content_policies: 0,
        denied: false,
        require_pii_redaction: false,
        matched: Array.from({ length: 1500 }, (_, i) => ({
          policy_id: `pol_${i}`,
          name: `Matched Policy ${String(i).padStart(4, "0")}`,
          priority: i + 1,
          mode: "enforce" as const,
          actions: {},
        })),
      },
      content_route_stage: {
        evaluated: false,
        matched: false,
        decision_model_configured: false,
      },
      candidate_order: Array.from({ length: 1500 }, (_, i) => ({
        member_index: i,
        provider_id: `mgw_${i}`,
        provider_name: `Provider ${String(i).padStart(4, "0")}`,
        backend_model: `model-${String(i).padStart(4, "0")}`,
        protocol: "anthropic" as const,
        priority: i,
        weight: 1,
      })),
      effective_outcome: { allowed: true, pii_masking_effective: false },
      overrides: [],
    } as never);

    renderWithQueryClient(<PolicySimulatorSheet tenant="acme" canManage onClose={vi.fn()} />);

    expect(await screen.findByRole("button", { name: "运行模拟" })).toBeVisible();
    expect(listProjects).not.toHaveBeenCalled();
    expect(listRouteGroups).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "运行模拟" }));
    const candidatesList = await screen.findByTestId("simulator-candidates-list");
    const matchedList = screen.getByTestId("simulator-matched-list");

    expect(candidatesList.querySelectorAll("[data-virtual-index]").length).toBeLessThan(30);
    expect(matchedList.querySelectorAll("[data-virtual-index]").length).toBeLessThan(30);
    expect(
      candidatesList.querySelector('div[data-slot="list-spacer"]:last-child')?.className,
    ).toContain("shrink-0");
    expect(
      matchedList.querySelector('div[data-slot="list-spacer"]:last-child')?.className,
    ).toContain("shrink-0");

    candidatesList.scrollTop = 1500 * 40;
    fireEvent.scroll(candidatesList);
    await waitFor(() =>
      expect(within(candidatesList).getByText("Provider 1499")).toBeInTheDocument(),
    );

    matchedList.scrollTop = 1500 * 46;
    fireEvent.scroll(matchedList);
    await waitFor(() =>
      expect(within(matchedList).getByText("Matched Policy 1499")).toBeInTheDocument(),
    );
  });
});
