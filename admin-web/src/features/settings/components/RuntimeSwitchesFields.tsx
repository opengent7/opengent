import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import {
  Field,
  FieldDescription,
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
type RuntimeSwitchesFieldsProps = {
  value: Switches;
  onChange: (next: Switches) => void;
};

/** 开关缺省（旧版服务端不返回）时的取值，与服务端默认值一致。 */
export const RUNTIME_SWITCH_DEFAULTS = {
  ide_terminal_env: "proxy_only",
  ide_extension_marketplace: "default",
  ide_extension_gallery_url: "",
  rebuild_snapshot_fallback: "auto_restore_latest",
  model_gateway_unrouted_keys: "allow_member_keys",
} as const satisfies Required<Switches>;

/** 补齐缺省的开关。 */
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

/** 开关是否与服务端的当前值不同。 */
export function switchesDirty(a: Switches, b: Switches): boolean {
  const x = withSwitchDefaults(a);
  const y = withSwitchDefaults(b);
  return (Object.keys(x) as (keyof Switches)[]).some((k) => x[k] !== y[k]);
}

/** 自定义扩展市场地址的前端校验（服务端另有完整校验）：https，不带查询参数与片段。 */
export function galleryURLValid(p: Switches): boolean {
  const s = withSwitchDefaults(p);
  if (s.ide_extension_marketplace !== "custom" && s.ide_extension_gallery_url === "") return true;
  try {
    const u = new URL(s.ide_extension_gallery_url);
    return (
      u.protocol === "https:" && u.host !== "" && u.search === "" && u.hash === "" && !u.username
    );
  } catch {
    return false;
  }
}

/**
 * 实例与 Runtime 的可选行为（产品负责人 2026-10-24：已确认的默认做法改为管理员开关，默认值保持原行为）：IDE 终端环境与
 * 扩展市场（待确认第 29 项）、沙箱重建回退到历史快照（第 30 项）、只走模型网关时没有路由组的协议（第 31 项）。
 */
export function RuntimeSwitchesFields({ value, onChange }: RuntimeSwitchesFieldsProps) {
  const { t } = useTranslation("settings");
  const v = withSwitchDefaults(value);
  const urlValid = galleryURLValid(value);
  return (
    <FieldSet>
      <FieldLegend>{t("runtimeSwitches.title")}</FieldLegend>
      <FieldDescription>{t("runtimeSwitches.description")}</FieldDescription>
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
              if (x === "default" || x === "disabled" || x === "custom")
                onChange({ ...v, ide_extension_marketplace: x });
            }}
          />
        </Field>
        {v.ide_extension_marketplace === "custom" ? (
          <Field data-invalid={!urlValid || undefined}>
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
              aria-invalid={!urlValid || undefined}
              onChange={(e) => onChange({ ...v, ide_extension_gallery_url: e.target.value.trim() })}
            />
            {!urlValid ? (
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
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("runtimeSwitches.unroutedKeys")}</FieldLabel>
            <HelpTip content={t("runtimeSwitches.unroutedKeysHelp")} />
          </div>
          <OptionSelect
            label={t("runtimeSwitches.unroutedKeys")}
            value={v.model_gateway_unrouted_keys}
            options={[
              { value: "allow_member_keys", label: t("runtimeSwitches.unroutedAllow") },
              { value: "block_all", label: t("runtimeSwitches.unroutedBlock") },
            ]}
            onChange={(x) => {
              if (x === "allow_member_keys" || x === "block_all")
                onChange({ ...v, model_gateway_unrouted_keys: x });
            }}
          />
        </Field>
      </FieldGroup>
    </FieldSet>
  );
}
