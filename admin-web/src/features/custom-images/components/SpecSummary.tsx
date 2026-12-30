import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import type { CustomImageSpec } from "~/features/custom-images/api";

type SpecFile = NonNullable<CustomImageSpec["files"]>[number];

function SpecFileDetails({ file }: { file: SpecFile }) {
  const [open, setOpen] = useState(false);
  return (
    <details
      className="rounded-md bg-muted/40 px-3 py-2"
      onToggle={(e) => setOpen(e.currentTarget.open)}
    >
      <summary className="cursor-pointer font-mono text-xs">
        {file.path} <span className="text-muted-foreground">{file.mode ?? "0644"}</span>
      </summary>
      {open ? (
        <pre className="mt-2 max-h-48 overflow-auto rounded bg-muted p-2 font-mono text-xs whitespace-pre-wrap">
          {file.content}
        </pre>
      ) : null}
    </details>
  );
}

type SpecSummaryProps = { spec: CustomImageSpec };

export function SpecSummary({ spec }: SpecSummaryProps) {
  const { t } = useTranslation("customImages");
  const lists = [
    { key: "apt", items: spec.apt ?? [] },
    { key: "npm", items: spec.npm ?? [] },
    { key: "pip", items: spec.pip ?? [] },
    { key: "pathPrepend", items: spec.path_prepend ?? [] },
  ] as const;
  const env = Object.entries(spec.env ?? {});
  const files = spec.files ?? [];
  const run = spec.run ?? [];
  const hasCustomProviders = spec.providers !== undefined;
  const empty =
    !hasCustomProviders &&
    lists.every((l) => l.items.length === 0) &&
    !env.length &&
    !files.length &&
    !run.length;
  if (empty) return <p className="text-sm text-muted-foreground">{t("spec.empty")}</p>;
  return (
    <dl className="grid grid-cols-1 gap-x-6 gap-y-4 text-sm md:grid-cols-[10rem_1fr]">
      {hasCustomProviders ? (
        <div className="contents">
          <dt className="text-muted-foreground">{t("spec.providers")}</dt>
          <dd className="flex flex-wrap gap-1.5">
            {(spec.providers ?? []).length === 0 ? (
              <Badge variant="secondary">{t("spec.providersNoneBadge")}</Badge>
            ) : (
              (spec.providers ?? []).map((p) => (
                <Badge key={p} variant="outline" className="font-mono">
                  {p}
                </Badge>
              ))
            )}
          </dd>
        </div>
      ) : null}
      {lists
        .filter((l) => l.items.length > 0)
        .map((l) => (
          <div key={l.key} className="contents">
            <dt className="text-muted-foreground">{t(`spec.${l.key}`)}</dt>
            <dd className="flex flex-wrap gap-1.5">
              {l.items.map((x) => (
                <Badge key={x} variant="outline" className="font-mono">
                  {x}
                </Badge>
              ))}
            </dd>
          </div>
        ))}
      {env.length > 0 ? (
        <div className="contents">
          <dt className="text-muted-foreground">{t("spec.env")}</dt>
          <dd className="flex flex-col gap-1 font-mono text-xs">
            {env.map(([k, v]) => (
              <span key={k} className="break-all">
                {k}={v}
              </span>
            ))}
          </dd>
        </div>
      ) : null}
      {files.length > 0 ? (
        <div className="contents">
          <dt className="text-muted-foreground">{t("spec.files")}</dt>
          <dd className="flex flex-col gap-2">
            {files.map((f) => (
              <SpecFileDetails key={f.path} file={f} />
            ))}
          </dd>
        </div>
      ) : null}
      {run.length > 0 ? (
        <div className="contents">
          <dt className="text-muted-foreground">{t("spec.run")}</dt>
          <dd className="flex flex-col gap-1.5">
            {run.map((cmd, i) => (
              <pre
                // oxlint-disable-next-line react/no-array-index-key -- 构建命令可以重复，顺序即身份。
                key={i}
                className="overflow-auto rounded-md bg-muted px-3 py-2 font-mono text-xs whitespace-pre-wrap"
              >
                {cmd}
              </pre>
            ))}
          </dd>
        </div>
      ) : null}
    </dl>
  );
}
