import type { components } from "@opengent/sdk";
import { ImageUpIcon, TriangleAlertIcon, XIcon } from "lucide-react";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import { errorMessage } from "~/api/errors";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { brandColors, parseHex } from "~/theme/brand";

type Tenant = components["schemas"]["Tenant"];
type Branding = components["schemas"]["Branding"];
const MAX_LOGO = 256 * 1024;
const TYPES = ["image/png", "image/jpeg", "image/webp"] as const;

/** 读文件为 base64（不含 data: 前缀）。 */
function toBase64(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const r = new FileReader();
    r.addEventListener("load", () => resolve(String(r.result).split(",")[1] ?? ""));
    r.addEventListener("error", () => reject(r.error));
    r.readAsDataURL(file);
  });
}

/**
 * 品牌（需求文档 §10.2.13、§10.4）：显示名、主色、浅色 / 深色 Logo。主色在浅色与深色背景上分别检查对比度，不足时提示
 * 该模式下会回退到默认强调色。
 */
export function BrandingCard({ tenant }: { tenant: Tenant }) {
  const { t } = useTranslation(["settings", "common"]);
  const [b, setB] = useState<Branding>(tenant.branding);
  const dirty = JSON.stringify(b) !== JSON.stringify(tenant.branding);
  const save = useApiMutation({
    mutationFn: () => api.branding.setTenant({ path: { tenant: tenant.slug }, body: b }),
    invalidate: [tenantKeys.detail(tenant.slug)],
    success: t("settings:saved"),
  });
  const color = b.primary_color ?? "";
  const colorValid = color === "" || parseHex(color) !== null;
  const lightOk = color === "" || brandColors(color, false) !== null;
  const darkOk = color === "" || brandColors(color, true) !== null;

  return (
    <Card className="max-w-2xl">
      <CardHeader>
        <CardTitle>{t("settings:branding.title")}</CardTitle>
        <CardDescription>{t("settings:branding.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="brand-name">{t("settings:branding.displayName")}</FieldLabel>
            <Input
              id="brand-name"
              placeholder={tenant.name}
              value={b.display_name ?? ""}
              onChange={(e) => setB({ ...b, display_name: e.target.value || undefined })}
            />
          </Field>
          <Field data-invalid={!colorValid}>
            <FieldLabel htmlFor="brand-color">{t("settings:branding.primaryColor")}</FieldLabel>
            <div className="flex items-center gap-2">
              <input
                type="color"
                aria-label={t("settings:branding.pickColor")}
                className="size-7 shrink-0 cursor-pointer rounded-md border bg-transparent"
                value={parseHex(color) ? color : "#000000"}
                onChange={(e) => setB({ ...b, primary_color: e.target.value })}
              />
              <Input
                id="brand-color"
                className="w-32 font-mono"
                placeholder="#7c3aed"
                value={color}
                onChange={(e) => setB({ ...b, primary_color: e.target.value.trim() || undefined })}
              />
              {color ? (
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => setB({ ...b, primary_color: undefined })}
                >
                  {t("settings:branding.reset")}
                </Button>
              ) : null}
            </div>
            <FieldDescription>{t("settings:branding.colorHelp")}</FieldDescription>
            {colorValid && (!lightOk || !darkOk) ? (
              <Alert>
                <TriangleAlertIcon />
                <AlertDescription>
                  {!lightOk && !darkOk
                    ? t("settings:branding.contrastBoth")
                    : !lightOk
                      ? t("settings:branding.contrastLight")
                      : t("settings:branding.contrastDark")}
                </AlertDescription>
              </Alert>
            ) : null}
            {colorValid && color ? <Preview color={color} /> : null}
          </Field>
          <div className="grid gap-4 sm:grid-cols-2">
            <LogoField
              tenant={tenant}
              label={t("settings:branding.logoLight")}
              value={b.logo_light_asset_id}
              onChange={(id) => setB({ ...b, logo_light_asset_id: id })}
              dark={false}
            />
            <LogoField
              tenant={tenant}
              label={t("settings:branding.logoDark")}
              value={b.logo_dark_asset_id}
              onChange={(id) => setB({ ...b, logo_dark_asset_id: id })}
              dark
            />
          </div>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end pt-4">
        <Button disabled={!dirty || !colorValid || save.isPending} onClick={() => save.mutate()}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}

/** 在浅色与深色两种背景上预览主色按钮（回退时显示默认色）。 */
function Preview({ color }: { color: string }) {
  const { t } = useTranslation("settings");
  return (
    <div className="grid grid-cols-2 gap-2" aria-label={t("branding.preview")}>
      {([false, true] as const).map((dark) => {
        const c = brandColors(color, dark);
        return (
          <div
            key={String(dark)}
            className={
              dark
                ? "dark rounded-md border bg-background p-3"
                : "rounded-md border bg-background p-3"
            }
          >
            <span
              className="inline-flex h-7 items-center rounded-md bg-primary px-3 text-xs font-medium text-primary-foreground"
              style={c ? { backgroundColor: c.primary, color: c.foreground } : undefined}
            >
              {dark ? t("branding.previewDark") : t("branding.previewLight")}
            </span>
          </div>
        );
      })}
    </div>
  );
}

function LogoField({
  tenant,
  label,
  value,
  onChange,
  dark,
}: {
  tenant: Tenant;
  label: string;
  value?: string;
  onChange: (id: string | undefined) => void;
  dark: boolean;
}) {
  const { t } = useTranslation("settings");
  const input = useRef<HTMLInputElement>(null);
  const [busy, setBusy] = useState(false);
  const upload = async (file: File) => {
    if (!(TYPES as readonly string[]).includes(file.type)) {
      toast.add({ type: "error", title: t("branding.logoType") });
      return;
    }
    if (file.size > MAX_LOGO) {
      toast.add({ type: "error", title: t("branding.logoSize") });
      return;
    }
    setBusy(true);
    try {
      const asset = await api.branding.createTenantBrandAsset({
        path: { tenant: tenant.slug },
        body: { content_type: file.type as (typeof TYPES)[number], data: await toBase64(file) },
      });
      onChange(asset.id);
    } catch (err) {
      toast.add({ type: "error", title: errorMessage(err) });
    } finally {
      setBusy(false);
    }
  };
  return (
    <Field>
      <FieldLabel>{label}</FieldLabel>
      <div
        className={
          dark
            ? "dark flex h-20 items-center justify-center rounded-md border bg-background"
            : "flex h-20 items-center justify-center rounded-md border bg-background"
        }
      >
        {value ? (
          <img
            src={`/api/v1/brand-assets/${value}`}
            alt={label}
            className="max-h-14 max-w-[80%] object-contain"
          />
        ) : (
          <span className="text-xs text-muted-foreground">{t("branding.noLogo")}</span>
        )}
      </div>
      <div className="flex gap-2">
        <input
          ref={input}
          type="file"
          accept={TYPES.join(",")}
          className="sr-only"
          aria-label={label}
          onChange={(e) => {
            const f = e.target.files?.[0];
            if (f) void upload(f);
            e.target.value = "";
          }}
        />
        <Button variant="outline" size="sm" disabled={busy} onClick={() => input.current?.click()}>
          {busy ? <Spinner data-icon="inline-start" /> : <ImageUpIcon data-icon="inline-start" />}
          {t("branding.upload")}
        </Button>
        {value ? (
          <Button variant="ghost" size="sm" onClick={() => onChange(undefined)}>
            <XIcon data-icon="inline-start" />
            {t("branding.remove")}
          </Button>
        ) : null}
      </div>
      <FieldDescription>{t("branding.logoHelp")}</FieldDescription>
    </Field>
  );
}
