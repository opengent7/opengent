import { FileArchiveIcon } from "~/components/icons";
import { useRef, useState } from "react";

import { Field, FieldDescription, FieldError } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { formatBytes } from "~/lib/format";
import { cn } from "~/lib/utils";

type ArchiveDropzoneProps = {
  file: File | null;
  onFileSelect: (file: File | null) => void;
  accept: string;
  label: string;
  help?: string;
  error?: string;
  invalid?: boolean;
  disabled?: boolean;
  loading?: boolean;
};

export function ArchiveDropzone({
  file,
  onFileSelect,
  accept,
  label,
  help,
  error,
  invalid = false,
  disabled = false,
  loading = false,
}: ArchiveDropzoneProps) {
  const inputRef = useRef<HTMLInputElement>(null);
  const [dragging, setDragging] = useState(false);

  return (
    <Field data-invalid={invalid}>
      <input
        ref={inputRef}
        type="file"
        accept={accept}
        className="sr-only"
        aria-label={label}
        onChange={(e) => onFileSelect(e.target.files?.[0] ?? null)}
      />
      <button
        type="button"
        disabled={disabled}
        className={cn(
          "flex w-full cursor-pointer flex-col items-center justify-center gap-2 rounded-lg border border-dashed p-6 text-center transition-colors outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50",
          dragging
            ? "border-primary bg-primary/10"
            : "border-border hover:border-primary/60 hover:bg-muted/40",
        )}
        onClick={() => inputRef.current?.click()}
        onDragOver={(e) => {
          e.preventDefault();
          setDragging(true);
        }}
        onDragLeave={() => setDragging(false)}
        onDrop={(e) => {
          e.preventDefault();
          setDragging(false);
          onFileSelect(e.dataTransfer.files[0] ?? null);
        }}
      >
        {loading ? (
          <Spinner className="size-6" />
        ) : (
          <FileArchiveIcon className="size-6 text-muted-foreground" />
        )}
        <span className="text-sm font-medium">{file ? file.name : label}</span>
        {file ? (
          <span className="text-xs text-muted-foreground">{formatBytes(file.size)}</span>
        ) : null}
      </button>
      {help ? <FieldDescription>{help}</FieldDescription> : null}
      {error ? <FieldError>{error}</FieldError> : null}
    </Field>
  );
}
