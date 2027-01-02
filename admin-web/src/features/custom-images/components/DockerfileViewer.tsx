import { useRowWindow } from "~/hooks/useRowWindow";
import { cn } from "~/lib/utils";

const DOCKERFILE_LINE_HEIGHT = 20;
const DOCKERFILE_VIEWPORT_HEIGHT = 384;
const DOCKERFILE_VIRTUAL_THRESHOLD = 100;

type DockerfileViewerProps = {
  dockerfile: string;
  ariaLabel?: string;
  className?: string;
  viewportHeight?: number;
};

export function DockerfileViewer({
  dockerfile,
  ariaLabel,
  className = "max-h-96",
  viewportHeight = DOCKERFILE_VIEWPORT_HEIGHT,
}: DockerfileViewerProps) {
  const lines = dockerfile ? dockerfile.split("\n") : [];
  const {
    range,
    ref: scroller,
    enabled,
  } = useRowWindow<HTMLPreElement>(
    lines.length,
    DOCKERFILE_LINE_HEIGHT,
    viewportHeight,
    DOCKERFILE_VIRTUAL_THRESHOLD,
  );
  if (!enabled) {
    return (
      <pre
        aria-label={ariaLabel}
        className={cn(
          className,
          "overflow-auto rounded-md bg-muted p-3 font-mono text-xs/relaxed whitespace-pre",
        )}
      >
        {dockerfile}
      </pre>
    );
  }
  let widestLine = "";
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]!;
    if (line.length > widestLine.length) widestLine = line;
  }
  const visibleLines = lines.slice(range.startIndex, range.endIndex);
  return (
    <pre
      ref={scroller}
      tabIndex={0}
      aria-label={ariaLabel}
      className={cn(
        className,
        "overflow-auto rounded-md bg-muted p-3 font-mono text-xs leading-5 whitespace-pre",
      )}
    >
      <div
        aria-hidden="true"
        data-slot="dockerfile-width-anchor"
        className="pointer-events-none invisible h-0 w-max overflow-hidden whitespace-pre select-none"
      >
        {widestLine}
      </div>
      {range.topSpacer > 0 ? <div aria-hidden="true" style={{ height: range.topSpacer }} /> : null}
      <div className="min-w-max">
        {visibleLines.map((line, offset) => (
          <div
            // oxlint-disable-next-line react/no-array-index-key -- Dockerfile lines are uniquely addressed by 0-based line index.
            key={range.startIndex + offset}
            data-line={range.startIndex + offset + 1}
            className="h-5 leading-5 whitespace-pre"
          >
            {line.length > 0 ? line : "\u00a0"}
          </div>
        ))}
      </div>
      {range.bottomSpacer > 0 ? (
        <div aria-hidden="true" style={{ height: range.bottomSpacer }} />
      ) : null}
    </pre>
  );
}
