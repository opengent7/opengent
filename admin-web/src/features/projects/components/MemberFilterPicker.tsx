import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import {
  projectMemberSearchQuery,
  tenantMemberSearchQuery,
  useMemberNames,
} from "~/features/projects/api";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";
import { cn } from "~/lib/utils";

const ALL = "__all__";

type MemberFilterPickerProps = {
  tenant: string;
  projectId?: string;
  label: string;
  allLabel: string;
  value?: string;
  onChange: (value: string | undefined) => void;
  extraOptions?: SearchPickerOption[];
  disabled?: boolean;
  className?: string;
  onOpenChange?: (open: boolean) => void;
};

export function MemberFilterPicker({
  tenant,
  projectId,
  label,
  allLabel,
  value,
  onChange,
  extraOptions = [],
  disabled = false,
  className,
  onOpenChange,
}: MemberFilterPickerProps) {
  const { t } = useTranslation("common");
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const q = useDebouncedValue(search.trim());
  const tenantResults = useQuery({
    ...tenantMemberSearchQuery(tenant, q),
    enabled: open && Boolean(tenant) && !projectId,
    placeholderData: keepPreviousData,
  });
  const projectResults = useQuery({
    ...projectMemberSearchQuery(tenant, projectId ?? "", q),
    enabled: open && Boolean(tenant) && Boolean(projectId),
    placeholderData: keepPreviousData,
  });
  const results = projectId ? projectResults : tenantResults;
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
        error={results.error}
        onRetry={() => void results.refetch()}
        truncated={Boolean(results.data?.next_page_token)}
        emptyText={t("search.noMembers")}
        disabled={disabled}
        onOpenChange={(next) => {
          setOpen(next);
          onOpenChange?.(next);
        }}
      />
    </div>
  );
}
