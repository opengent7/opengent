import type { SearchPickerOption } from "~/components/SearchPicker";

export const ALL_FILTER_VALUE = "__all__";

export function buildFilterOptions(
  items: readonly SearchPickerOption[],
  query: string,
  allLabel: string,
): SearchPickerOption[] {
  const trimmed = query.trim();
  const needle = trimmed.toLowerCase();
  const options: SearchPickerOption[] = [
    ...(!needle ? [{ value: ALL_FILTER_VALUE, label: allLabel }] : []),
    ...items.filter(
      (o) =>
        !needle || o.label.toLowerCase().includes(needle) || o.value.toLowerCase().includes(needle),
    ),
  ];
  if (needle && !options.some((o) => o.value.toLowerCase() === needle)) {
    options.push({ value: trimmed, label: trimmed });
  }
  return options;
}
