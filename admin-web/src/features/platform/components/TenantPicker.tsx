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

type TenantPickerProps = {
  id?: string;
  label: string;
  placeholder: string;
  value?: string;
  onChange: (tenantId: string | undefined) => void;
  /** 设置时第一项是"全部"（值为 undefined），用于列表筛选；只在没有输入搜索词时显示。 */
  allLabel?: string;
  /** 只把满足条件的租户作为候选（例如只选启用的租户）。 */
  filter?: (tenant: Tenant) => boolean;
  /** 候选的显示文本，默认是租户名称。 */
  optionLabel?: (tenant: Tenant) => string;
  disabled?: boolean;
};

/** 租户单选器（超级管理员）：按名称或标识在服务端搜索，不拉取全部租户；已选租户的名称按 ID 读取。 */
export function TenantPicker({
  id,
  label,
  placeholder,
  value,
  onChange,
  allLabel,
  filter,
  optionLabel = (x) => x.name,
  disabled = false,
}: TenantPickerProps) {
  const { t } = useTranslation("common");
  const [search, setSearch] = useState("");
  const q = useDebouncedValue(search.trim());
  const results = useQuery({ ...platformTenantSearchQuery(q), placeholderData: keepPreviousData });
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
      truncated={Boolean(results.data?.next_page_token)}
      emptyText={t("search.noTenants")}
      disabled={disabled}
    />
  );
}
