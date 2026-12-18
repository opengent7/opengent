export function hasUnsafeReturnCharacter(value: string): boolean {
  for (const character of value) {
    const code = character.charCodeAt(0);
    if (code <= 0x1f || code === 0x7f || character === "\\") return true;
  }
  return false;
}

export function safeRedirect(target: unknown): string {
  if (typeof target !== "string" || !target.startsWith("/") || target.startsWith("//")) return "/";
  if (hasUnsafeReturnCharacter(target)) return "/";
  if (target.startsWith("/login") || target.startsWith("/change-password")) return "/";
  return target;
}
