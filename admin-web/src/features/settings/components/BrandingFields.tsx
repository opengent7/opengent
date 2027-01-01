import type { components } from "@opengent/sdk";
import { ImageUpIcon, PaletteIcon, TriangleAlertIcon, XIcon } from "~/components/icons";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { errorMessage } from "~/api/errors";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import { brandColors, parseHex } from "~/theme/brand";

type Branding = components["schemas"]["Branding"];
const MAX_LOGO = 256 * 1024;
const TYPES = ["image/png", "image/jpeg", "image/webp"] as const;

function toBase64(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const r = new FileReader();
    r.addEventListener("load", () => resolve(String(r.result).split(",")[1] ?? ""));
    r.addEventListener("error", () => reject(r.error));
    r.readAsDataURL(file);
  });
}

export function brandingValid(b: Branding): boolean {
  return !b.primary_color || parseHex(b.primary_color) !== null;
}

export type BrandAssetUpload = { content_type: (typeof TYPES)[number]; data: string };
type BrandingFieldsProps = {
  value: Branding;
  onChange: (branding: Branding) => void;
  fallbackName: string;
  upload: (body: BrandAssetUpload) => Promise<{ id: string }>;
};
type PreviewProps = { color: string };
type LogoFieldProps = {
  label: string;
  value?: string;
  onChange: (id: string | undefined) => void;
  dark: boolean;
  upload: (body: BrandAssetUpload) => Promise<{ id: string }>;
};

export function BrandingFields({
  value: b,
  onChange: setB,
  fallbackName,
  upload,
}: BrandingFieldsProps) {
  const { t } = useTranslation(["settings", "common"]);
  const color = b.primary_color ?? "";
  const parsedHex = parseHex(color);
  const colorValid = color === "" || parsedHex !== null;
  const lightOk = color === "" || brandColors(color, false) !== null;
  const darkOk = color === "" || brandColors(color, true) !== null;
  return (
    <FieldGroup>
      <Field>
        <FieldLabel htmlFor="brand-name">{t("settings:branding.displayName")}</FieldLabel>
        <Input
          id="brand-name"
          maxLength={100}
          placeholder={fallbackName}
          value={b.display_name ?? ""}
          onChange={(e) => setB({ ...b, display_name: e.target.value || undefined })}
        />
      </Field>
      <Field data-invalid={!colorValid || undefined}>
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="brand-color">{t("settings:branding.primaryColor")}</FieldLabel>
          <HelpTip content={t("settings:branding.colorHelp")} />
        </div>
        <div className="flex items-center gap-2">
          <div
            className={
              parsedHex
                ? "relative size-8 shrink-0 overflow-hidden rounded-md border"
                : "relative flex size-8 shrink-0 items-center justify-center overflow-hidden rounded-md border border-dashed bg-muted text-muted-foreground"
            }
            style={parsedHex ? { backgroundColor: color } : undefined}
          >
            {parsedHex ? null : <PaletteIcon className="pointer-events-none size-4" />}
            <input
              type="color"
              aria-label={t("settings:branding.pickColor")}
              className="absolute inset-0 size-full cursor-pointer opacity-0"
              value={parsedHex ? color : "#2563eb"}
              onChange={(e) => setB({ ...b, primary_color: e.target.value })}
            />
          </div>
          <Input
            id="brand-color"
            className="w-32 font-mono"
            placeholder="#2563eb"
            aria-invalid={!colorValid || undefined}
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
        {!colorValid ? <FieldError>{t("settings:branding.colorInvalid")}</FieldError> : null}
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
          label={t("settings:branding.logoLight")}
          value={b.logo_light_asset_id}
          onChange={(id) => setB({ ...b, logo_light_asset_id: id })}
          dark={false}
          upload={upload}
        />
        <LogoField
          label={t("settings:branding.logoDark")}
          value={b.logo_dark_asset_id}
          onChange={(id) => setB({ ...b, logo_dark_asset_id: id })}
          dark
          upload={upload}
        />
      </div>
    </FieldGroup>
  );
}

function Preview({ color }: PreviewProps) {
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

async function runLogoUpload(args: {
  file: File;
  save: LogoFieldProps["upload"];
  onChange: (id: string) => void;
  setBusy: (v: boolean) => void;
}): Promise<void> {
  args.setBusy(true);
  try {
    const asset = await args.save({
      content_type: args.file.type as (typeof TYPES)[number],
      data: await toBase64(args.file),
    });
    args.onChange(asset.id);
  } catch (err) {
    toast.add({ type: "error", title: errorMessage(err) });
  } finally {
    args.setBusy(false);
  }
}

function LogoField({ label, value, onChange, dark, upload: save }: LogoFieldProps) {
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
    await runLogoUpload({ file, save, onChange, setBusy });
  };
  return (
    <Field>
      <div className="flex items-center gap-1.5">
        <FieldLabel>{label}</FieldLabel>
        <HelpTip content={t("branding.logoHelp")} />
      </div>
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
    </Field>
  );
}
