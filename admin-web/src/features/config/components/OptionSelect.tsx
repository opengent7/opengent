import { SearchableSelect } from "~/components/SearchPicker";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "~/components/ui/select";

type OptionSelectProps = {
  label: string;
  value: string | undefined;
  options: { value: string; label: string; disabled?: boolean }[];
  onChange: (v: string) => void;
  placeholder?: string;
  disabled?: boolean;
  className?: string;
  onOpenChange?: (open: boolean) => void;
};

export function OptionSelect({
  label,
  value,
  options,
  onChange,
  placeholder,
  disabled,
  className,
  onOpenChange,
}: OptionSelectProps) {
  if (options.length > 60)
    return (
      <SearchableSelect
        label={label}
        options={options}
        value={value}
        className={className ?? "w-full"}
        onChange={onChange}
        placeholder={placeholder}
        disabled={disabled}
        onOpenChange={onOpenChange}
      />
    );
  return (
    <Select<string>
      value={value ?? null}
      items={options}
      disabled={disabled}
      onOpenChange={onOpenChange}
      onValueChange={(v) => {
        if (v !== null) onChange(v);
      }}
    >
      <SelectTrigger aria-label={label} className={className ?? "w-full"}>
        <SelectValue placeholder={placeholder} />
      </SelectTrigger>
      <SelectContent>
        <SelectGroup>
          {options.map((o) => (
            <SelectItem key={o.value} value={o.value} disabled={o.disabled}>
              {o.label}
            </SelectItem>
          ))}
        </SelectGroup>
      </SelectContent>
    </Select>
  );
}
