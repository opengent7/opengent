import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldLabel } from "~/components/ui/field";
import { Textarea } from "~/components/ui/textarea";
import { isForbiddenMcpHeader } from "~/features/capabilities/secretFilter";

const HEADER_NAME_RE = /^[A-Za-z0-9-]{1,128}$/;
// oxlint-disable-next-line no-control-regex -- Matches backend controlCharPattern to reject control chars.
const CONTROL_RE = /[\x00-\x1f\x7f]/;

export type ParsedHeadersResult = {
  headers: Record<string, string> | undefined;
  invalidLines: number[];
  tooMany: boolean;
};

export function parseCustomHeadersInput(
  raw: string,
  options?: { forbidOpenGentPrefix?: boolean },
): ParsedHeadersResult {
  const lines = raw.split("\n");
  const out: Record<string, string> = {};
  const invalidLines: number[] = [];
  for (let i = 0; i < lines.length; i++) {
    const trimmed = lines[i]?.trim() ?? "";
    if (!trimmed) continue;
    const idx = trimmed.indexOf(":");
    if (idx <= 0) {
      invalidLines.push(i + 1);
      continue;
    }
    const k = trimmed.slice(0, idx).trim();
    const v = trimmed.slice(idx + 1).trim();
    if (
      !HEADER_NAME_RE.test(k) ||
      isForbiddenMcpHeader(k) ||
      (options?.forbidOpenGentPrefix && k.toLowerCase().startsWith("x-opengent-")) ||
      !v ||
      v.length > 1024 ||
      CONTROL_RE.test(v)
    ) {
      invalidLines.push(i + 1);
      continue;
    }
    out[k] = v;
  }
  const count = Object.keys(out).length;
  return {
    headers: count > 0 ? out : undefined,
    invalidLines,
    tooMany: count > 10,
  };
}

type HeadersEditorFieldProps = {
  id: string;
  label: string;
  existingNames: readonly string[];
  originChanged?: boolean;
  value: string;
  onChange: (value: string) => void;
  clearHeaders: boolean;
  onClearHeadersChange: (clear: boolean) => void;
  parsed: ParsedHeadersResult;
  invalidMessage: string;
  helpMessage: string;
  tooManyMessage: string;
};

export function HeadersEditorField({
  id,
  label,
  existingNames,
  originChanged = false,
  value,
  onChange,
  clearHeaders,
  onClearHeadersChange,
  parsed,
  invalidMessage,
  helpMessage,
  tooManyMessage,
}: HeadersEditorFieldProps) {
  const { t } = useTranslation("settings");
  const hasExisting = existingNames.length > 0;
  const invalid = parsed.invalidLines.length > 0 || parsed.tooMany;
  const effectiveClearDisabled = !originChanged && clearHeaders;

  return (
    <Field data-invalid={invalid}>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      {hasExisting ? (
        <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
          <span>{t("otlp.existingHeaders")}</span>
          {existingNames.map((h) => (
            <Badge key={h} variant="secondary" className="font-mono text-xs">
              {h}
            </Badge>
          ))}
        </div>
      ) : null}
      <Textarea
        id={id}
        rows={3}
        className="font-mono text-xs"
        aria-invalid={invalid}
        placeholder="Authorization: Bearer ..."
        disabled={effectiveClearDisabled}
        value={value}
        onChange={(e) => onChange(e.target.value)}
      />
      {invalid ? (
        <FieldError>{parsed.tooMany ? tooManyMessage : invalidMessage}</FieldError>
      ) : (
        <FieldDescription>
          {hasExisting
            ? originChanged
              ? t("otlp.headersOriginChangeHint")
              : t("otlp.headersReplaceWarning")
            : helpMessage}
        </FieldDescription>
      )}
      {hasExisting && !originChanged ? (
        <label className="mt-1 flex items-center gap-2 text-xs">
          <Checkbox
            checked={clearHeaders}
            onCheckedChange={(c) => {
              const next = Boolean(c);
              onClearHeadersChange(next);
              if (next) onChange("");
            }}
          />
          <span>{t("otlp.clearHeaders")}</span>
        </label>
      ) : null}
    </Field>
  );
}
