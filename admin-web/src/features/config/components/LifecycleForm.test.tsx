import "~/i18n";

import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vite-plus/test";

import { LifecycleForm } from "~/features/config/components/LifecycleForm";
import { type LifecycleSettings, PLATFORM_LIFECYCLE_DEFAULTS } from "~/features/config/lifecycle";
import { i18n } from "~/i18n";

function renderForm(inherited?: Partial<Record<keyof LifecycleSettings, unknown>>) {
  let latest: LifecycleSettings = {};
  function Harness() {
    const [value, setValue] = useState<LifecycleSettings>({});
    return (
      <LifecycleForm
        idPrefix="lc-test"
        value={value}
        inherited={inherited}
        onChange={(next) => {
          latest = next;
          setValue(next);
        }}
      />
    );
  }
  render(<Harness />);
  return () => latest;
}

describe("LifecycleForm", () => {
  it("falls back to safe platform defaults instead of destructive minimums when inherited is absent", async () => {
    const user = userEvent.setup();
    const getLatest = renderForm();

    await user.click(
      screen.getByRole("checkbox", {
        name: i18n.t("config:lifecycle.override", {
          field: i18n.t("config:lifecycle.fields.idle_timeout_minutes"),
        }),
      }),
    );
    await user.click(
      screen.getByRole("checkbox", {
        name: i18n.t("config:lifecycle.override", {
          field: i18n.t("config:lifecycle.fields.deletion_grace_hours"),
        }),
      }),
    );
    await user.click(
      screen.getByRole("checkbox", {
        name: i18n.t("config:lifecycle.override", {
          field: i18n.t("config:lifecycle.fields.reclaim_after_days"),
        }),
      }),
    );

    expect(getLatest()).toEqual({
      idle_timeout_minutes: PLATFORM_LIFECYCLE_DEFAULTS.idle_timeout_minutes,
      deletion_grace_hours: PLATFORM_LIFECYCLE_DEFAULTS.deletion_grace_hours,
      reclaim_after_days: PLATFORM_LIFECYCLE_DEFAULTS.reclaim_after_days,
    });
  });

  it("prefers inherited upper-level values over platform defaults", async () => {
    const user = userEvent.setup();
    const getLatest = renderForm({ idle_timeout_minutes: 240 });

    await user.click(
      screen.getByRole("checkbox", {
        name: i18n.t("config:lifecycle.override", {
          field: i18n.t("config:lifecycle.fields.idle_timeout_minutes"),
        }),
      }),
    );
    expect(getLatest()).toEqual({ idle_timeout_minutes: 240 });
  });

  it("toggles scheduled snapshot interval off and back on via the explicit switch", async () => {
    const user = userEvent.setup();
    const getLatest = renderForm({ snapshot_interval_hours: 12 });

    await user.click(
      screen.getByRole("checkbox", {
        name: i18n.t("config:lifecycle.override", {
          field: i18n.t("config:lifecycle.fields.snapshot_interval_hours"),
        }),
      }),
    );
    expect(getLatest()).toEqual({ snapshot_interval_hours: 12 });

    const offSwitch = screen.getByRole("switch", {
      name: i18n.t("config:lifecycle.off"),
    });
    expect(offSwitch).not.toBeChecked();

    await user.click(offSwitch);
    expect(getLatest()).toEqual({ snapshot_interval_hours: 0 });
    expect(
      screen.getByRole("spinbutton", {
        name: i18n.t("config:lifecycle.fields.snapshot_interval_hours"),
      }),
    ).toBeDisabled();

    await user.click(offSwitch);
    expect(getLatest()).toEqual({ snapshot_interval_hours: 24 });
  });

  it("enforces boundedByInherited upper limits and disables Never hibernate when upper > 0", async () => {
    const user = userEvent.setup();
    let lastValid = true;
    function Harness() {
      const [value, setValue] = useState<LifecycleSettings>({ idle_timeout_minutes: 60 });
      return (
        <LifecycleForm
          idPrefix="lc-bound"
          value={value}
          inherited={{ idle_timeout_minutes: 120 }}
          boundedByInherited
          onChange={(next, valid) => {
            lastValid = valid;
            setValue(next);
          }}
        />
      );
    }
    render(<Harness />);

    expect(screen.getByRole("switch", { name: i18n.t("config:lifecycle.never") })).toHaveAttribute(
      "aria-disabled",
      "true",
    );

    const input = screen.getByRole("spinbutton", {
      name: i18n.t("config:lifecycle.fields.idle_timeout_minutes"),
    });
    await user.clear(input);
    await user.type(input, "240");
    expect(lastValid).toBe(false);
    expect(screen.getByText(i18n.t("config:lifecycle.aboveUpper", { max: 120 }))).toBeVisible();
  });

  it("locks all controls when disabled is true", () => {
    render(
      <LifecycleForm
        idPrefix="lc-locked"
        value={{ idle_timeout_minutes: 60 }}
        disabled
        onChange={() => {}}
      />,
    );
    expect(
      screen.getByRole("checkbox", {
        name: i18n.t("config:lifecycle.override", {
          field: i18n.t("config:lifecycle.fields.idle_timeout_minutes"),
        }),
      }),
    ).toHaveAttribute("aria-disabled", "true");
    expect(
      screen.getByRole("spinbutton", {
        name: i18n.t("config:lifecycle.fields.idle_timeout_minutes"),
      }),
    ).toBeDisabled();
  });
});
