import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import type { CustomImageSpec } from "~/features/custom-images/api";

const SPEC_SUMMARY_BATCH = 50;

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

function BatchOverflowFooter({
  shown,
  total,
  onShowMore,
}: {
  shown: number;
  total: number;
  onShowMore: () => void;
}) {
  const { t } = useTranslation("common");
  if (shown >= total) return null;
  return (
    <div className="flex flex-wrap items-center gap-2 pt-1">
      <span className="text-xs text-muted-foreground tabular-nums">
        {t("table.showingOf", { shown, total })}
      </span>
      <Button type="button" variant="ghost" size="xs" onClick={onShowMore}>
        {t("actions.showMore")}
      </Button>
    </div>
  );
}

function PackageBadgeList({ items }: { items: readonly string[] }) {
  const [limitState, setLimitState] = useState({ items, limit: SPEC_SUMMARY_BATCH });
  const limit = limitState.items === items ? limitState.limit : SPEC_SUMMARY_BATCH;
  const visible = items.length > limit ? items.slice(0, limit) : items;
  return (
    <div className="flex flex-col gap-1.5">
      <div className="flex flex-wrap gap-1.5">
        {visible.map((x) => (
          <Badge key={x} variant="outline" className="font-mono">
            {x}
          </Badge>
        ))}
      </div>
      <BatchOverflowFooter
        shown={visible.length}
        total={items.length}
        onShowMore={() => setLimitState({ items, limit: limit + SPEC_SUMMARY_BATCH })}
      />
    </div>
  );
}

function EnvEntryList({ entries }: { entries: readonly [string, string][] }) {
  const [limitState, setLimitState] = useState({ entries, limit: SPEC_SUMMARY_BATCH });
  const limit = limitState.entries === entries ? limitState.limit : SPEC_SUMMARY_BATCH;
  const visible = entries.length > limit ? entries.slice(0, limit) : entries;
  return (
    <div className="flex flex-col gap-1 font-mono text-xs">
      {visible.map(([k, v]) => (
        <span key={k} className="break-all">
          {k}={v}
        </span>
      ))}
      <BatchOverflowFooter
        shown={visible.length}
        total={entries.length}
        onShowMore={() => setLimitState({ entries, limit: limit + SPEC_SUMMARY_BATCH })}
      />
    </div>
  );
}

function FilesList({ files }: { files: readonly SpecFile[] }) {
  const [limitState, setLimitState] = useState({ files, limit: SPEC_SUMMARY_BATCH });
  const limit = limitState.files === files ? limitState.limit : SPEC_SUMMARY_BATCH;
  const visible = files.length > limit ? files.slice(0, limit) : files;
  return (
    <div className="flex flex-col gap-2">
      {visible.map((f) => (
        <SpecFileDetails key={f.path} file={f} />
      ))}
      <BatchOverflowFooter
        shown={visible.length}
        total={files.length}
        onShowMore={() => setLimitState({ files, limit: limit + SPEC_SUMMARY_BATCH })}
      />
    </div>
  );
}

function RunCommandsList({ commands }: { commands: readonly string[] }) {
  const [limitState, setLimitState] = useState({ commands, limit: SPEC_SUMMARY_BATCH });
  const limit = limitState.commands === commands ? limitState.limit : SPEC_SUMMARY_BATCH;
  const visible = commands.length > limit ? commands.slice(0, limit) : commands;
  return (
    <div className="flex flex-col gap-1.5">
      {visible.map((cmd, i) => (
        <pre
          // oxlint-disable-next-line react/no-array-index-key -- 构建命令可以重复，顺序即身份。
          key={i}
          className="overflow-auto rounded-md bg-muted px-3 py-2 font-mono text-xs whitespace-pre-wrap"
        >
          {cmd}
        </pre>
      ))}
      <BatchOverflowFooter
        shown={visible.length}
        total={commands.length}
        onShowMore={() => setLimitState({ commands, limit: limit + SPEC_SUMMARY_BATCH })}
      />
    </div>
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
              <PackageBadgeList items={spec.providers ?? []} />
            )}
          </dd>
        </div>
      ) : null}
      {lists
        .filter((l) => l.items.length > 0)
        .map((l) => (
          <div key={l.key} className="contents">
            <dt className="text-muted-foreground">{t(`spec.${l.key}`)}</dt>
            <dd>
              <PackageBadgeList items={l.items} />
            </dd>
          </div>
        ))}
      {env.length > 0 ? (
        <div className="contents">
          <dt className="text-muted-foreground">{t("spec.env")}</dt>
          <dd>
            <EnvEntryList entries={env} />
          </dd>
        </div>
      ) : null}
      {files.length > 0 ? (
        <div className="contents">
          <dt className="text-muted-foreground">{t("spec.files")}</dt>
          <dd>
            <FilesList files={files} />
          </dd>
        </div>
      ) : null}
      {run.length > 0 ? (
        <div className="contents">
          <dt className="text-muted-foreground">{t("spec.run")}</dt>
          <dd>
            <RunCommandsList commands={run} />
          </dd>
        </div>
      ) : null}
    </dl>
  );
}
