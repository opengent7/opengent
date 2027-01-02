import type { SearchPickerOption } from "~/components/SearchPicker";

export const ALL_FILTER_VALUE = "__all__";

type FilterOptionsIndex = {
  lowerValues: string[];
  lowerLabels: string[];
  lowerValueSet: Set<string>;
};

const filterOptionsIndexCache = new WeakMap<readonly SearchPickerOption[], FilterOptionsIndex>();

function getFilterOptionsIndex(items: readonly SearchPickerOption[]): FilterOptionsIndex {
  let cached = filterOptionsIndexCache.get(items);
  if (cached) return cached;
  const lowerValues = new Array<string>(items.length);
  const lowerLabels = new Array<string>(items.length);
  const lowerValueSet = new Set<string>();
  for (let i = 0; i < items.length; i++) {
    const item = items[i]!;
    const lv = item.value.toLowerCase();
    lowerValues[i] = lv;
    lowerLabels[i] = item.label.toLowerCase();
    lowerValueSet.add(lv);
  }
  cached = { lowerValues, lowerLabels, lowerValueSet };
  filterOptionsIndexCache.set(items, cached);
  return cached;
}

export function buildFilterOptions(
  items: readonly SearchPickerOption[],
  query: string,
  allLabel: string,
): SearchPickerOption[] {
  const trimmed = query.trim();
  const needle = trimmed.toLowerCase();
  if (!needle) {
    return [{ value: ALL_FILTER_VALUE, label: allLabel }, ...items];
  }
  const index = getFilterOptionsIndex(items);
  const options: SearchPickerOption[] = [];
  for (let i = 0; i < items.length; i++) {
    if (index.lowerLabels[i]!.includes(needle) || index.lowerValues[i]!.includes(needle)) {
      options.push(items[i]!);
    }
  }
  if (!index.lowerValueSet.has(needle)) {
    options.push({ value: trimmed, label: trimmed });
  }
  return options;
}
