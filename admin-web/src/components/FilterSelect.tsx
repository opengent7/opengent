import { lazy, Suspense } from "react";

import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "~/components/ui/select";
import { Skeleton } from "~/components/ui/skeleton";

const LazySearchableSelect = lazy(() =>
  import("~/components/SearchPicker").then((m) => ({ default: m.SearchableSelect })),
);

const ALL = "__all__";

type FilterSelectProps = {
  label: string;
  allLabel: string;
  value?: string;
  options: { value: string; label: string }[];
  onChange: (v: string | undefined) => void;
};

export function FilterSelect({ label, allLabel, value, options, onChange }: FilterSelectProps) {
  const items = [{ value: ALL, label: allLabel }, ...options];
  if (options.length > 60) {
    return (
      <Suspense fallback={<Skeleton className="h-8 min-w-32" />}>
        <LazySearchableSelect
          label={label}
          options={items}
          value={value ?? ALL}
          className="h-8 min-w-32"
          onChange={(v) => onChange(!v || v === ALL ? undefined : v)}
        />
      </Suspense>
    );
  }
  return (
    <Select<string>
      value={value ?? ALL}
      items={items}
      onValueChange={(v) => onChange(!v || v === ALL ? undefined : v)}
    >
      <SelectTrigger size="sm" aria-label={label} className="min-w-32">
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
