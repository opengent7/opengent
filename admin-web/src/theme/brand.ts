const HEX = /^#([0-9a-f]{6})$/i;

const MIN_BRAND_CONTRAST = 3;

type RGB = [number, number, number];

export function parseHex(hex: string): RGB | null {
  const m = HEX.exec(hex.trim());
  if (!m?.[1]) return null;
  const n = Number.parseInt(m[1], 16);
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
}

function channel(c: number): number {
  const s = c / 255;
  return s <= 0.04045 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
}

function luminance([r, g, b]: RGB): number {
  return 0.2126 * channel(r) + 0.7152 * channel(g) + 0.0722 * channel(b);
}

export function contrast(a: RGB, b: RGB): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x) as [number, number];
  return (hi + 0.05) / (lo + 0.05);
}

const BACKGROUND: Record<"light" | "dark", RGB> = { light: [253, 253, 253], dark: [10, 10, 10] };
const WHITE: RGB = [255, 255, 255];
const BLACK: RGB = [0, 0, 0];

export type BrandColors = { primary: string; foreground: string };

export function brandColors(hex: string | undefined, dark: boolean): BrandColors | null {
  const rgb = hex ? parseHex(hex) : null;
  if (!rgb) return null;
  if (contrast(rgb, BACKGROUND[dark ? "dark" : "light"]) < MIN_BRAND_CONTRAST) return null;
  return {
    primary: hex!.toLowerCase(),
    foreground: contrast(rgb, WHITE) >= contrast(rgb, BLACK) ? "#ffffff" : "#000000",
  };
}

export function applyBrand(root: HTMLElement, colors: BrandColors | null): void {
  const props = [
    "--action-primary",
    "--text-on-action",
    "--border-focus",
    "--primary",
    "--primary-foreground",
    "--ring",
    "--sidebar-primary",
    "--sidebar-primary-foreground",
  ] as const;
  if (!colors) {
    for (const p of props) root.style.removeProperty(p);
    return;
  }
  root.style.setProperty("--action-primary", colors.primary);
  root.style.setProperty("--text-on-action", colors.foreground);
  root.style.setProperty("--border-focus", colors.primary);
  root.style.setProperty("--primary", colors.primary);
  root.style.setProperty("--primary-foreground", colors.foreground);
  root.style.setProperty("--ring", colors.primary);
  root.style.setProperty("--sidebar-primary", colors.primary);
  root.style.setProperty("--sidebar-primary-foreground", colors.foreground);
}
