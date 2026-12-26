import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { describe, expect, it } from "vite-plus/test";

const ICONS_SOURCE = readFileSync(resolve(import.meta.dirname, "icons.ts"), "utf8");

describe("icons facade", () => {
  it("uses direct @tabler/icons-react/icons/* subpath exports instead of the root barrel", () => {
    const runtimeBarrelImports = ICONS_SOURCE.split("\n").filter(
      (line) =>
        /from\s+["']@tabler\/icons-react["']/.test(line) && !/^\s*import\s+type\b/.test(line),
    );
    expect(runtimeBarrelImports).toEqual([]);

    const subpathExports = new Map(
      [
        ...ICONS_SOURCE.matchAll(
          /export\s+\{\s*default\s+as\s+(\w+)\s*\}\s+from\s+["']@tabler\/icons-react\/icons\/(Icon\w+)["'];/g,
        ),
      ].map((m) => [m[1], m[2]]),
    );

    expect(subpathExports.size).toBe(120);
    expect(subpathExports.get("CheckIcon")).toBe("IconCheck");
    expect(subpathExports.get("CircleAlertIcon")).toBe("IconAlertCircle");
    expect(subpathExports.get("AlertTriangleIcon")).toBe("IconAlertTriangle");
    expect(subpathExports.get("TriangleAlertIcon")).toBe("IconAlertTriangle");
    expect(subpathExports.get("XIcon")).toBe("IconX");
    expect(subpathExports.get("Loader2Icon")).toBe("IconLoader2");
    expect(subpathExports.get("LoaderCircleIcon")).toBe("IconLoader2");
    expect(subpathExports.get("OctagonXIcon")).toBe("IconOctagonMinus");
    expect(subpathExports.get("InfoIcon")).toBe("IconInfoCircle");
    expect(subpathExports.get("CopyIcon")).toBe("IconCopy");
    expect(subpathExports.get("ChevronLeftIcon")).toBe("IconChevronLeft");
    expect(subpathExports.get("ChevronRightIcon")).toBe("IconChevronRight");
    expect(subpathExports.get("MoonIcon")).toBe("IconMoon");
    expect(subpathExports.get("SunIcon")).toBe("IconSun");
    expect(subpathExports.get("LanguagesIcon")).toBe("IconLanguage");
    expect(subpathExports.get("MonitorIcon")).toBe("IconDeviceDesktop");
  });
});
