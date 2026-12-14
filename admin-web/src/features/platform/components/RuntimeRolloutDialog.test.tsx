import type { components } from "@opengent/sdk";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { toast } from "~/components/ui/toast";
import { RuntimeRolloutDialog } from "~/features/platform/components/RuntimeRolloutDialog";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

type Runtime = components["schemas"]["RuntimeVersion"];
type Rollout = components["schemas"]["RuntimeRollout"];

afterEach(() => vi.restoreAllMocks());

const RUNTIME: Runtime = {
  id: "rtv_1",
  version: "0.5.0",
  image: `registry.example.com/opengent/runtime@sha256:${"a".repeat(64)}`,
  t3_version: "0.0.48",
  runtime_agent_version: "0.5.0",
  min_client_version: "",
  agent_constraints: {},
  features: ["trusted_issuer"],
  installed_clis: {},
  manifest_source: "image_labels",
  status: "published",
  is_default: false,
  blocked_reason: "",
  created_at: "2026-12-01T00:00:00Z",
};

const ROLLOUT: Rollout = {
  id: "rtr_1",
  runtime_version_id: "rtv_1",
  strategy: "canary",
  canary_percent: 20,
  failure_threshold_percent: 20,
  status: "active",
  pause_reason: "",
  created_by: "usr_admin",
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
  progress: {
    pending: 0,
    upgrading: 0,
    applied: 2,
    failed: 0,
    remaining_eligible: 8,
  },
};

describe("RuntimeRolloutDialog", () => {
  it("renders promote failures inline inside the dialog without firing a duplicate error toast", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.runtimes, "promoteRollout").mockRejectedValue(
      new ApiError(500, "INTERNAL", "promote failed", {}, "req_promote_fail"),
    );
    const addToast = vi.spyOn(toast, "add");
    const onClose = vi.fn();

    renderWithQueryClient(
      <RuntimeRolloutDialog versions={[RUNTIME]} rollout={ROLLOUT} onClose={onClose} />,
    );

    const dialog = await screen.findByRole("dialog");
    await user.click(
      within(dialog).getByRole("button", { name: i18n.t("platform:rollouts.promote") }),
    );

    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("req_promote_fail");
    expect(addToast).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });
});
