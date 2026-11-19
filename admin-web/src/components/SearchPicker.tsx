import { ChevronsUpDownIcon } from "lucide-react";
import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "~/components/ui/command";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { Spinner } from "~/components/ui/spinner";

export type SearchPickerOption = { value: string; label: string };

type SearchPickerProps = {
  id?: string;
  /** 可访问名称（与字段标签一致）。 */
  label: string;
  placeholder: string;
  value: SearchPickerOption | null;
  /** 当前搜索词对应的候选（由调用方按搜索词向服务端查询，已去抖）。 */
  options: SearchPickerOption[];
  search: string;
  onSearchChange: (search: string) => void;
  onChange: (option: SearchPickerOption) => void;
  loading?: boolean;
  /** 结果被截断（还有下一页）时提示继续输入缩小范围。 */
  truncated?: boolean;
  emptyText: string;
  disabled?: boolean;
};

/** 服务端搜索的单选器：候选可能有成千上万个，不一次拉全量，输入时按搜索词请求前几十个。 */
export function SearchPicker({
  id,
  label,
  placeholder,
  value,
  options,
  search,
  onSearchChange,
  onChange,
  loading = false,
  truncated = false,
  emptyText,
  disabled = false,
}: SearchPickerProps) {
  const { t } = useTranslation("common");
  const [open, setOpen] = useState(false);
  const popupId = useId();
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <Button
            id={id}
            type="button"
            variant="outline"
            role="combobox"
            aria-label={value ? `${label}: ${value.label}` : label}
            aria-expanded={open}
            aria-controls={popupId}
            disabled={disabled}
            className="w-full justify-between font-normal"
          />
        }
      >
        <span className={value ? "truncate" : "truncate text-muted-foreground"}>
          {value?.label ?? placeholder}
        </span>
        <ChevronsUpDownIcon data-icon="inline-end" className="text-muted-foreground" />
      </PopoverTrigger>
      <PopoverContent id={popupId} align="start" className="w-(--anchor-width) min-w-64 gap-0 p-0">
        <Command shouldFilter={false}>
          <CommandInput
            value={search}
            onValueChange={onSearchChange}
            placeholder={t("search.placeholder")}
            aria-label={t("search.placeholder")}
          />
          <CommandList>
            <CommandEmpty>{loading ? <Spinner className="mx-auto" /> : emptyText}</CommandEmpty>
            {options.length > 0 ? (
              <CommandGroup>
                {options.map((o) => (
                  <CommandItem
                    key={o.value}
                    value={o.value}
                    data-checked={o.value === value?.value}
                    onSelect={() => {
                      onChange(o);
                      setOpen(false);
                    }}
                  >
                    <span className="truncate">{o.label}</span>
                  </CommandItem>
                ))}
                {truncated ? (
                  <p className="px-2.5 py-1.5 text-xs text-muted-foreground">
                    {t("search.refine")}
                  </p>
                ) : null}
              </CommandGroup>
            ) : null}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  );
}
