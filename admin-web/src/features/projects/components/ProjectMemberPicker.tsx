import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import { projectMemberSearchQuery, useMemberNames } from "~/features/projects/api";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

type ProjectMemberPickerProps = {
  id?: string;
  tenant: string;
  project: string;
  label: string;
  placeholder: string;
  value: string;
  onChange: (userId: string) => void;
  exclude?: readonly string[];
  disabled?: boolean;
};

export function ProjectMemberPicker({
  id,
  tenant,
  project,
  label,
  placeholder,
  value,
  onChange,
  exclude = [],
  disabled = false,
}: ProjectMemberPickerProps) {
  const { t } = useTranslation("common");
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const q = useDebouncedValue(search.trim());
  const results = useQuery({
    ...projectMemberSearchQuery(tenant, project, q),
    enabled: open && Boolean(tenant) && Boolean(project),
    placeholderData: keepPreviousData,
  });
  const [picked, setPicked] = useState<SearchPickerOption | null>(null);
  const names = useMemberNames(tenant, picked?.value === value ? [] : [value]);
  const options = (results.data?.items ?? [])
    .filter((m) => !exclude.includes(m.user_id))
    .map((m) => ({ value: m.user_id, label: m.name ? `${m.name} / ${m.email}` : m.email }));
  const selected: SearchPickerOption | null = !value
    ? null
    : picked?.value === value
      ? picked
      : { value, label: names.name(value) };
  return (
    <SearchPicker
      id={id}
      label={label}
      placeholder={placeholder}
      value={selected}
      options={options}
      search={search}
      onSearchChange={setSearch}
      onChange={(o) => {
        setSearch("");
        setPicked(o);
        onChange(o.value);
      }}
      loading={results.isFetching}
      error={results.error}
      onRetry={() => void results.refetch()}
      truncated={Boolean(results.data?.next_page_token)}
      emptyText={t("search.noMembers")}
      disabled={disabled || !project}
      onOpenChange={(next) => {
        setOpen(next);
        if (next && Boolean(tenant) && Boolean(project) && results.isError && !results.isFetching) {
          void results.refetch({ cancelRefetch: false });
        }
      }}
    />
  );
}
