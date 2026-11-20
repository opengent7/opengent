import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import { tenantMemberSearchQuery, useMemberNames } from "~/features/projects/api";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";
import { cn } from "~/lib/utils";

const ALL = "__all__";

type MemberFilterPickerProps = {
  tenant: string;
  label: string;
  allLabel: string;
  value?: string;
  onChange: (value: string | undefined) => void;
  /** 固定在成员之前的选项（例如审计的"系统"）；只在没有输入搜索词时显示。 */
  extraOptions?: SearchPickerOption[];
  disabled?: boolean;
  className?: string;
};

/** 列表工具栏的成员筛选：按姓名或邮箱在服务端搜索，不拉取租户的全部成员；第一项是"全部"（值为 undefined）。 */
export function MemberFilterPicker({
  tenant,
  label,
  allLabel,
  value,
  onChange,
  extraOptions = [],
  disabled = false,
  className,
}: MemberFilterPickerProps) {
  const { t } = useTranslation("common");
  const [search, setSearch] = useState("");
  const q = useDebouncedValue(search.trim());
  const results = useQuery({
    ...tenantMemberSearchQuery(tenant, q),
    enabled: Boolean(tenant),
    placeholderData: keepPreviousData,
  });
  const extra = extraOptions.find((o) => o.value === value);
  const names = useMemberNames(tenant, extra ? [] : [value]);
  const options: SearchPickerOption[] = [
    ...(q ? [] : [{ value: ALL, label: allLabel }, ...extraOptions]),
    ...(results.data?.items ?? []).map((m) => ({ value: m.user_id, label: m.name || m.email })),
  ];
  const selected: SearchPickerOption | null = value
    ? (extra ?? { value, label: names.name(value) })
    : null;
  return (
    <div className={cn("w-48", className)}>
      <SearchPicker
        label={label}
        placeholder={allLabel}
        value={selected}
        options={options}
        search={search}
        onSearchChange={setSearch}
        onChange={(o) => {
          setSearch("");
          onChange(o.value === ALL ? undefined : o.value);
        }}
        loading={results.isFetching}
        truncated={Boolean(results.data?.next_page_token)}
        emptyText={t("search.noMembers")}
        disabled={disabled}
      />
    </div>
  );
}
