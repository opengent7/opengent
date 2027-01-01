import { PlusIcon, Trash2Icon } from "~/components/icons";
import { useRef } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { isForbiddenMcpHeader } from "~/features/capabilities/secretFilter";

const HEADER_NAME_RE = /^[A-Za-z0-9-]{1,128}$/;

function hasControlChar(s: string): boolean {
  for (let i = 0; i < s.length; i += 1) {
    const code = s.charCodeAt(i);
    if (code <= 0x1f || code === 0x7f) return true;
  }
  return false;
}

export type HeaderRow = {
  id: string;
  key: string;
  value: string;
};

export type ParsedHeadersResult = {
  headers: Record<string, string> | undefined;
  invalidLines: number[];
  tooMany: boolean;
};

function isValidHeaderPair(
  k: string,
  v: string,
  options?: { forbidOpenGentPrefix?: boolean },
): boolean {
  return (
    HEADER_NAME_RE.test(k) &&
    !isForbiddenMcpHeader(k) &&
    !(options?.forbidOpenGentPrefix && k.toLowerCase().startsWith("x-opengent-")) &&
    v.length > 0 &&
    v.length <= 1024 &&
    !hasControlChar(v)
  );
}

export function parseHeaderRows(
  rows: readonly HeaderRow[],
  options?: { forbidOpenGentPrefix?: boolean },
): ParsedHeadersResult {
  const out: Record<string, string> = {};
  const invalidLines: number[] = [];
  for (let i = 0; i < rows.length; i += 1) {
    const k = rows[i]?.key.trim() ?? "";
    const v = rows[i]?.value.trim() ?? "";
    if (!k && !v) continue;
    if (!isValidHeaderPair(k, v, options)) {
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

export function parseCustomHeadersInput(
  raw: string,
  options?: { forbidOpenGentPrefix?: boolean },
): ParsedHeadersResult {
  const lines = raw.split("\n");
  const out: Record<string, string> = {};
  const invalidLines: number[] = [];
  for (let i = 0; i < lines.length; i += 1) {
    const trimmed = lines[i]?.trim() ?? "";
    if (!trimmed) continue;
    const idx = trimmed.indexOf(":");
    if (idx <= 0) {
      invalidLines.push(i + 1);
      continue;
    }
    const k = trimmed.slice(0, idx).trim();
    const v = trimmed.slice(idx + 1).trim();
    if (!isValidHeaderPair(k, v, options)) {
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
  rows: readonly HeaderRow[];
  onRowsChange: (rows: HeaderRow[]) => void;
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
  rows,
  onRowsChange,
  clearHeaders,
  onClearHeadersChange,
  parsed,
  invalidMessage,
  helpMessage,
  tooManyMessage,
}: HeadersEditorFieldProps) {
  const { t } = useTranslation("settings");
  const nextId = useRef(rows.length + 1);
  const hasExisting = existingNames.length > 0;
  const invalid = parsed.invalidLines.length > 0 || parsed.tooMany;
  const effectiveClearDisabled = !originChanged && clearHeaders;

  const updateRow = (rowId: string, patch: Partial<Pick<HeaderRow, "key" | "value">>) => {
    onRowsChange(rows.map((r) => (r.id === rowId ? { ...r, ...patch } : r)));
  };

  const addRow = () => {
    const newId = `${id}-${nextId.current}`;
    nextId.current += 1;
    onRowsChange([...rows, { id: newId, key: "", value: "" }]);
  };

  return (
    <Field data-invalid={invalid || undefined}>
      <FieldLabel>{label}</FieldLabel>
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
      <div className="flex flex-col gap-2">
        {rows.map((row, idx) => {
          const rowInvalid = parsed.invalidLines.includes(idx + 1);
          return (
            <div key={row.id} className="flex items-center gap-2">
              <Input
                aria-label={t("otlp.headerKeyAria", { n: idx + 1 })}
                className="w-40 shrink-0 font-mono text-xs sm:w-44"
                placeholder={t("otlp.headerKeyPlaceholder")}
                disabled={effectiveClearDisabled}
                aria-invalid={rowInvalid || undefined}
                value={row.key}
                onChange={(e) => updateRow(row.id, { key: e.target.value })}
              />
              <Input
                aria-label={t("otlp.headerValueAria", { n: idx + 1 })}
                className="min-w-0 flex-1 font-mono text-xs"
                placeholder={t("otlp.headerValuePlaceholder")}
                disabled={effectiveClearDisabled}
                aria-invalid={rowInvalid || undefined}
                value={row.value}
                onChange={(e) => updateRow(row.id, { value: e.target.value })}
              />
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                disabled={effectiveClearDisabled}
                aria-label={t("otlp.removeHeaderAria", { n: idx + 1 })}
                onClick={() => onRowsChange(rows.filter((r) => r.id !== row.id))}
              >
                <Trash2Icon />
              </Button>
            </div>
          );
        })}
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="self-start"
          disabled={effectiveClearDisabled || rows.length >= 10}
          onClick={addRow}
        >
          <PlusIcon data-icon="inline-start" />
          {t("otlp.addHeader")}
        </Button>
      </div>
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
              if (next) onRowsChange([]);
            }}
          />
          <span>{t("otlp.clearHeaders")}</span>
        </label>
      ) : null}
    </Field>
  );
}
