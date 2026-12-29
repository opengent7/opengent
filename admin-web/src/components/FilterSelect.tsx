import type { ComponentProps } from "react";

import {
  invokeLazyChunkLoader,
  LazyChunkBoundary,
  type LazyChunkLoader,
} from "~/components/LazyChunkBoundary";
import type { SearchableSelect } from "~/components/SearchPicker";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "~/components/ui/select";
import { Skeleton } from "~/components/ui/skeleton";

const MAX_NATIVE_OPTIONS = 60;
const ALL = "__all__";

const loadSearchableSelect: LazyChunkLoader<ComponentProps<typeof SearchableSelect>> = () =>
  import("~/components/SearchPicker").then((m) => ({ default: m.SearchableSelect }));

type FilterSelectOption = { value: string; label: string };

type FilterSelectProps = {
  label: string;
  allLabel: string;
  value?: string;
  options: FilterSelectOption[];
  onChange: (v: string | undefined) => void;
};

function buildFallbackItems(
  allLabel: string,
  options: FilterSelectOption[],
  value: string | undefined,
): FilterSelectOption[] {
  const firstBatch = options.slice(0, MAX_NATIVE_OPTIONS);
  const hasSelected =
    value === undefined || value === ALL || firstBatch.some((o) => o.value === value);
  const selectedOption = hasSelected ? undefined : options.find((o) => o.value === value);
  return [
    { value: ALL, label: allLabel },
    ...(selectedOption ? [selectedOption] : []),
    ...firstBatch,
  ];
}

function NativeFilterSelect({
  label,
  value,
  items,
  onChange,
  onFocusTrigger,
}: {
  label: string;
  value?: string;
  items: FilterSelectOption[];
  onChange: (v: string | undefined) => void;
  onFocusTrigger?: () => void;
}) {
  return (
    <Select<string>
      value={value ?? ALL}
      items={items}
      onValueChange={(v) => onChange(!v || v === ALL ? undefined : v)}
    >
      <SelectTrigger size="sm" aria-label={label} className="min-w-32" onFocus={onFocusTrigger}>
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectGroup>
          {items.map((o) => (
            <SelectItem key={o.value} value={o.value}>
              {o.label}
            </SelectItem>
          ))}
        </SelectGroup>
      </SelectContent>
    </Select>
  );
}

export function FilterSelect({ label, allLabel, value, options, onChange }: FilterSelectProps) {
  if (options.length > MAX_NATIVE_OPTIONS) {
    const items = [{ value: ALL, label: allLabel }, ...options];
    const fallbackItems = buildFallbackItems(allLabel, options, value);
    return (
      <LazyChunkBoundary
        load={loadSearchableSelect}
        componentProps={{
          label,
          options: items,
          value: value ?? ALL,
          className: "h-8 min-w-32",
          onChange: (v) => onChange(!v || v === ALL ? undefined : v),
        }}
        fallback={<Skeleton className="h-8 min-w-32" />}
        renderError={(_error, retry) => (
          <NativeFilterSelect
            label={label}
            value={value}
            items={fallbackItems}
            onChange={onChange}
            onFocusTrigger={() => {
              void invokeLazyChunkLoader(loadSearchableSelect)
                .then(() => retry())
                .catch(() => undefined);
            }}
          />
        )}
      />
    );
  }
  const items = [{ value: ALL, label: allLabel }, ...options];
  return <NativeFilterSelect label={label} value={value} items={items} onChange={onChange} />;
}
