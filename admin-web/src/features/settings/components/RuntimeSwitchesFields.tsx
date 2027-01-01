import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import {
  Field,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { OptionSelect } from "~/features/config/components/OptionSelect";

type Policy = components["schemas"]["TenantSecurityPolicy"];
type Switches = Pick<
  Policy,
  | "ide_terminal_env"
  | "ide_extension_marketplace"
  | "ide_extension_gallery_url"
  | "rebuild_snapshot_fallback"
  | "model_gateway_unrouted_keys"
>;
type RuntimeOnlySwitches = Pick<
  Policy,
  | "ide_terminal_env"
  | "ide_extension_marketplace"
  | "ide_extension_gallery_url"
  | "rebuild_snapshot_fallback"
>;
type RuntimeSwitchesFieldsProps = {
  value: RuntimeOnlySwitches;
  onChange: (next: RuntimeOnlySwitches) => void;
};

export const RUNTIME_SWITCH_DEFAULTS = {
  ide_terminal_env: "proxy_only",
  ide_extension_marketplace: "default",
  ide_extension_gallery_url: "",
  rebuild_snapshot_fallback: "auto_restore_latest",
  model_gateway_unrouted_keys: "allow_member_keys",
} as const satisfies Required<Switches>;

export function withSwitchDefaults(p: Switches): Required<Switches> {
  return {
    ide_terminal_env: p.ide_terminal_env ?? RUNTIME_SWITCH_DEFAULTS.ide_terminal_env,
    ide_extension_marketplace:
      p.ide_extension_marketplace ?? RUNTIME_SWITCH_DEFAULTS.ide_extension_marketplace,
    ide_extension_gallery_url:
      p.ide_extension_gallery_url ?? RUNTIME_SWITCH_DEFAULTS.ide_extension_gallery_url,
    rebuild_snapshot_fallback:
      p.rebuild_snapshot_fallback ?? RUNTIME_SWITCH_DEFAULTS.rebuild_snapshot_fallback,
    model_gateway_unrouted_keys:
      p.model_gateway_unrouted_keys ?? RUNTIME_SWITCH_DEFAULTS.model_gateway_unrouted_keys,
  };
}

export function switchesDirty(a: Switches, b: Switches): boolean {
  const x = withSwitchDefaults(a);
  const y = withSwitchDefaults(b);
  return (Object.keys(x) as (keyof Switches)[]).some((k) => x[k] !== y[k]);
}

export function galleryURLValid(p: Switches): boolean {
  const s = withSwitchDefaults(p);
  if (s.ide_extension_marketplace !== "custom" && s.ide_extension_gallery_url === "") return true;
  if (s.ide_extension_gallery_url.length > 2048) return false;
  try {
    const u = new URL(s.ide_extension_gallery_url);
    return (
      u.protocol === "https:" &&
      u.host !== "" &&
      u.search === "" &&
      u.hash === "" &&
      !u.username &&
      !u.password
    );
  } catch {
    return false;
  }
}

export function RuntimeSwitchesFields({ value, onChange }: RuntimeSwitchesFieldsProps) {
  const { t } = useTranslation("settings");
  const [urlTouched, setUrlTouched] = useState(false);
  const v = {
    ide_terminal_env: value.ide_terminal_env ?? RUNTIME_SWITCH_DEFAULTS.ide_terminal_env,
    ide_extension_marketplace:
      value.ide_extension_marketplace ?? RUNTIME_SWITCH_DEFAULTS.ide_extension_marketplace,
    ide_extension_gallery_url:
      value.ide_extension_gallery_url ?? RUNTIME_SWITCH_DEFAULTS.ide_extension_gallery_url,
    rebuild_snapshot_fallback:
      value.rebuild_snapshot_fallback ?? RUNTIME_SWITCH_DEFAULTS.rebuild_snapshot_fallback,
  };
  const urlValid = galleryURLValid(v);
  const showUrlError = (urlTouched || v.ide_extension_gallery_url !== "") && !urlValid;
  return (
    <FieldSet>
      <FieldLegend>{t("runtimeSwitches.title")}</FieldLegend>
      <FieldGroup>
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("runtimeSwitches.ideTerminalEnv")}</FieldLabel>
            <HelpTip content={t("runtimeSwitches.ideTerminalEnvHelp")} />
          </div>
          <OptionSelect
            label={t("runtimeSwitches.ideTerminalEnv")}
            value={v.ide_terminal_env}
            options={[
              { value: "proxy_only", label: t("runtimeSwitches.ideTerminalProxyOnly") },
              { value: "inherit_t3", label: t("runtimeSwitches.ideTerminalInheritT3") },
            ]}
            onChange={(x) => {
              if (x === "proxy_only" || x === "inherit_t3") onChange({ ...v, ide_terminal_env: x });
            }}
          />
        </Field>
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("runtimeSwitches.ideMarketplace")}</FieldLabel>
            <HelpTip content={t("runtimeSwitches.ideMarketplaceHelp")} />
          </div>
          <OptionSelect
            label={t("runtimeSwitches.ideMarketplace")}
            value={v.ide_extension_marketplace}
            options={[
              { value: "default", label: t("runtimeSwitches.ideMarketplaceDefault") },
              { value: "disabled", label: t("runtimeSwitches.ideMarketplaceDisabled") },
              { value: "custom", label: t("runtimeSwitches.ideMarketplaceCustom") },
            ]}
            onChange={(x) => {
              if (x === "default" || x === "disabled" || x === "custom") {
                setUrlTouched(false);
                onChange({
                  ...v,
                  ide_extension_marketplace: x,
                  ...(x !== "custom" ? { ide_extension_gallery_url: "" } : {}),
                });
              }
            }}
          />
        </Field>
        {v.ide_extension_marketplace === "custom" ? (
          <Field data-invalid={showUrlError || undefined}>
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="ide-gallery-url">
                {t("runtimeSwitches.ideGalleryURL")}
              </FieldLabel>
              <HelpTip content={t("runtimeSwitches.ideGalleryURLHelp")} />
            </div>
            <Input
              id="ide-gallery-url"
              type="url"
              placeholder="https://open-vsx.example.com"
              value={v.ide_extension_gallery_url}
              aria-invalid={showUrlError || undefined}
              onBlur={() => setUrlTouched(true)}
              onChange={(e) => onChange({ ...v, ide_extension_gallery_url: e.target.value.trim() })}
            />
            {showUrlError ? (
              <FieldError>{t("runtimeSwitches.ideGalleryURLInvalid")}</FieldError>
            ) : null}
          </Field>
        ) : null}
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("runtimeSwitches.rebuildFallback")}</FieldLabel>
            <HelpTip content={t("runtimeSwitches.rebuildFallbackHelp")} />
          </div>
          <OptionSelect
            label={t("runtimeSwitches.rebuildFallback")}
            value={v.rebuild_snapshot_fallback}
            options={[
              { value: "auto_restore_latest", label: t("runtimeSwitches.rebuildFallbackAuto") },
              { value: "require_confirmation", label: t("runtimeSwitches.rebuildFallbackConfirm") },
            ]}
            onChange={(x) => {
              if (x === "auto_restore_latest" || x === "require_confirmation")
                onChange({ ...v, rebuild_snapshot_fallback: x });
            }}
          />
        </Field>
      </FieldGroup>
    </FieldSet>
  );
}
