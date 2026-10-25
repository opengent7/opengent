import type { components } from "@opengent/sdk";
import { PlusIcon, XIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { OptionSelect } from "~/features/config/components/OptionSelect";

export type ValueRef = components["schemas"]["SecretValueRef"];
const LITERAL = "__literal__";

type ValueRowsProps = {
  label: string;
  rows: ValueRef[];
  onChange: (rows: ValueRef[]) => void;
  secrets: { id: string; name: string }[];
  namePlaceholder: string;
  /** 请求头可以给密钥加前缀（例如 "Bearer "）。 */
  withPrefix?: boolean;
};

/** 环境变量或请求头：每行一个名称，值为字面值或平台密钥引用（配置中只出现环境变量引用，§3.6）。 */
export function ValueRows({
  label,
  rows,
  onChange,
  secrets,
  namePlaceholder,
  withPrefix,
}: ValueRowsProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const set = (i: number, patch: Partial<ValueRef>) =>
    onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  const options = [
    { value: LITERAL, label: t("capabilities:mcp.literal") },
    ...secrets.map((s) => ({ value: s.id, label: t("capabilities:mcp.secret", { name: s.name }) })),
  ];
  return (
    <div className="flex flex-col gap-2" role="group" aria-label={label}>
      {rows.map((r, i) => (
        // oxlint-disable-next-line react/no-array-index-key -- 可编辑行没有稳定 ID。
        <div key={i} className="flex flex-wrap items-center gap-2">
          <Input
            aria-label={t("capabilities:mcp.rowName", { label, n: i + 1 })}
            className="w-40 font-mono"
            placeholder={namePlaceholder}
            value={r.name}
            onChange={(e) => set(i, { name: e.target.value })}
          />
          <OptionSelect
            className="w-44"
            label={t("capabilities:mcp.rowSource", { label, n: i + 1 })}
            value={r.secret_id ?? LITERAL}
            options={options}
            onChange={(v) =>
              set(
                i,
                v === LITERAL
                  ? { secret_id: undefined, prefix: undefined }
                  : { secret_id: v, value: undefined },
              )
            }
          />
          {r.secret_id ? (
            withPrefix ? (
              <Input
                aria-label={t("capabilities:mcp.rowPrefix", { label, n: i + 1 })}
                className="w-28 font-mono"
                placeholder="Bearer "
                value={r.prefix ?? ""}
                onChange={(e) => set(i, { prefix: e.target.value || undefined })}
              />
            ) : null
          ) : (
            <Input
              aria-label={t("capabilities:mcp.rowValue", { label, n: i + 1 })}
              className="w-48 flex-1 font-mono"
              value={r.value ?? ""}
              onChange={(e) => set(i, { value: e.target.value })}
            />
          )}
          <Button
            variant="ghost"
            size="icon"
            aria-label={t("capabilities:mcp.removeRow", { label, n: i + 1 })}
            onClick={() => onChange(rows.filter((_, j) => j !== i))}
          >
            <XIcon />
          </Button>
        </div>
      ))}
      <Button
        variant="outline"
        size="sm"
        className="self-start"
        onClick={() => onChange([...rows, { name: "" }])}
      >
        <PlusIcon data-icon="inline-start" />
        {t("common:actions.add")}
      </Button>
    </div>
  );
}
