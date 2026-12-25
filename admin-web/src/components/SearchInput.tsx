import { SearchIcon, XIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { cn } from "~/lib/utils";

type SearchInputProps = {
  value: string;
  onChange: (next: string) => void;
  onClear?: () => void;
  placeholder: string;
  ariaLabel?: string;
  className?: string;
};

export function SearchInput({
  value,
  onChange,
  onClear,
  placeholder,
  ariaLabel,
  className,
}: SearchInputProps) {
  const { t } = useTranslation("common");
  return (
    <InputGroup className={cn("w-60", className)}>
      <InputGroupInput
        aria-label={ariaLabel ?? placeholder}
        placeholder={placeholder}
        value={value}
        onChange={(e) => onChange(e.target.value)}
      />
      <InputGroupAddon>
        <SearchIcon />
      </InputGroupAddon>
      {value ? (
        <InputGroupAddon align="inline-end">
          <InputGroupButton
            aria-label={t("actions.clear")}
            onClick={onClear ?? (() => onChange(""))}
          >
            <XIcon />
          </InputGroupButton>
        </InputGroupAddon>
      ) : null}
    </InputGroup>
  );
}
