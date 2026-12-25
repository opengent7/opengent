import { type Ref, useEffect, useImperativeHandle } from "react";
import { useTranslation } from "react-i18next";

import { SearchIcon, XIcon } from "~/components/icons";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";

export type SearchInputHandle = { clear: () => void; resetDraft: () => void };

type Props = {
  ref?: Ref<SearchInputHandle>;
  value: string | undefined;
  onCommit: (value: string | undefined) => void;
  onHasTextChange?: (hasText: boolean) => void;
  className: string;
  placeholder: string;
  "aria-label"?: string;
  clearSize?: "icon-xs" | "xs";
};

export function DebouncedSearchInput({
  ref,
  value,
  onCommit,
  onHasTextChange,
  className,
  placeholder,
  "aria-label": label,
  clearSize,
}: Props) {
  const { t } = useTranslation("common");
  const { text, onChange, clear, resetDraft } = useSyncedDebouncedFilter(value, onCommit);
  useImperativeHandle(ref, () => ({ clear, resetDraft }), [clear, resetDraft]);
  const hasText = text.trim() !== "";
  useEffect(() => {
    onHasTextChange?.(hasText);
  }, [hasText, onHasTextChange]);

  return (
    <InputGroup className={className}>
      <InputGroupInput
        placeholder={placeholder}
        aria-label={label}
        value={text}
        onChange={(event) => onChange(event.target.value)}
      />
      <InputGroupAddon>
        <SearchIcon />
      </InputGroupAddon>
      {text ? (
        <InputGroupAddon align="inline-end">
          <InputGroupButton size={clearSize} aria-label={t("actions.clear")} onClick={clear}>
            <XIcon />
          </InputGroupButton>
        </InputGroupAddon>
      ) : null}
    </InputGroup>
  );
}
