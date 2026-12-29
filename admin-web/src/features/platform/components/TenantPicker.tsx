import type { components } from "@opengent/sdk";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import { useTenantNames } from "~/features/platform/api";
import { platformTenantSearchQuery } from "~/features/tenants/api";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

type Tenant = components["schemas"]["Tenant"];

const ALL = "__all__";
const defaultTenantOptionLabel = (x: Tenant) => x.name;

type TenantPickerProps = {
  id?: string;
  label: string;
  placeholder: string;
  value?: string;
  onChange: (tenantId: string | undefined) => void;
  allLabel?: string;
  filter?: (tenant: Tenant) => boolean;
  optionLabel?: (tenant: Tenant) => string;
  disabled?: boolean;
};

export function TenantPicker({
  id,
  label,
  placeholder,
  value,
  onChange,
  allLabel,
  filter,
  optionLabel = defaultTenantOptionLabel,
  disabled = false,
}: TenantPickerProps) {
  const { t } = useTranslation("common");
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const q = useDebouncedValue(search.trim());
  const results = useQuery({
    ...platformTenantSearchQuery(q),
    enabled: open,
    placeholderData: keepPreviousData,
  });
  const [picked, setPicked] = useState<SearchPickerOption | null>(null);
  const names = useTenantNames(value && picked?.value !== value ? [value] : []);
  const options: SearchPickerOption[] = [
    ...(allLabel && !q ? [{ value: ALL, label: allLabel }] : []),
    ...(results.data?.items ?? [])
      .filter((x) => !filter || filter(x))
      .map((x) => ({ value: x.id, label: optionLabel(x) })),
  ];
  const known = value ? names.tenant(value) : undefined;
  const selected: SearchPickerOption | null = !value
    ? null
    : picked?.value === value
      ? picked
      : { value, label: known ? optionLabel(known) : value };
  return (
    <SearchPicker
      id={id}
      label={label}
      placeholder={allLabel ?? placeholder}
      searchPlaceholder={t("search.placeholderTenant")}
      value={selected}
      options={options}
      search={search}
      onSearchChange={setSearch}
      onChange={(o) => {
        setSearch("");
        if (o.value === ALL) {
          setPicked(null);
          onChange(undefined);
          return;
        }
        setPicked(o);
        onChange(o.value);
      }}
      loading={results.isFetching}
      error={results.error}
      onRetry={() => void results.refetch()}
      truncated={Boolean(results.data?.next_page_token)}
      emptyText={t("search.noTenants")}
      disabled={disabled}
      onOpenChange={(next) => {
        setOpen(next);
        if (next && results.isError && !results.isFetching) {
          void results.refetch({ cancelRefetch: false });
        }
      }}
    />
  );
}
