/**
 * 租户品牌主色（需求文档 §10.2.13、§10.4）：主色覆盖 --primary / --ring；与当前背景的对比度达不到 WCAG AA 时回退到主题默认色。
 * 主色用作按钮底色、链接与焦点环，按非文本 UI 组件的 AA 标准（3:1，WCAG 1.4.11）检查与背景的对比度；按钮文字从黑白中选
 * 对比度更高的一个（≥ 4.5:1 总能满足其中之一）。
 */

const HEX = /^#([0-9a-f]{6})$/i;

export const MIN_BRAND_CONTRAST = 3;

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

export function luminance([r, g, b]: RGB): number {
  return 0.2126 * channel(r) + 0.7152 * channel(g) + 0.0722 * channel(b);
}

export function contrast(a: RGB, b: RGB): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x) as [number, number];
  return (hi + 0.05) / (lo + 0.05);
}

/** 两种模式的背景色（与 index.css 的 --background 对应的 sRGB 近似值）。 */
const BACKGROUND: Record<"light" | "dark", RGB> = { light: [253, 253, 253], dark: [10, 10, 10] };
const WHITE: RGB = [255, 255, 255];
const BLACK: RGB = [0, 0, 0];

export type BrandColors = { primary: string; foreground: string };

/** 计算品牌主色在某个模式下的取值；对比度不足或格式不合法时返回 null（使用主题默认色）。 */
export function brandColors(hex: string | undefined, dark: boolean): BrandColors | null {
  const rgb = hex ? parseHex(hex) : null;
  if (!rgb) return null;
  if (contrast(rgb, BACKGROUND[dark ? "dark" : "light"]) < MIN_BRAND_CONTRAST) return null;
  return {
    primary: hex!.toLowerCase(),
    foreground: contrast(rgb, WHITE) >= contrast(rgb, BLACK) ? "#ffffff" : "#000000",
  };
}

/** 把品牌主色写入 <html> 的行内变量；colors 为 null 时清除覆盖。 */
export function applyBrand(root: HTMLElement, colors: BrandColors | null): void {
  const props = ["--primary", "--primary-foreground", "--ring", "--sidebar-primary"] as const;
  if (!colors) {
    for (const p of props) root.style.removeProperty(p);
    return;
  }
  root.style.setProperty("--primary", colors.primary);
  root.style.setProperty("--primary-foreground", colors.foreground);
  root.style.setProperty("--ring", colors.primary);
  root.style.setProperty("--sidebar-primary", colors.primary);
}
