export function classifyTarget(input: string): "domain" | "cidr" | null {
  const v = input.trim();
  if (/^(\d{1,3}\.){3}\d{1,3}(\/\d{1,2})?$/.test(v)) {
    const [ip, bits] = v.split("/");
    const ok =
      ip!.split(".").every((o) => Number(o) <= 255) && (bits === undefined || Number(bits) <= 32);
    return ok ? "cidr" : null;
  }
  if (/^[0-9a-f:]+(\/\d{1,3})?$/i.test(v) && v.includes(":")) return "cidr";
  return validDomainPattern(v) ? "domain" : null;
}

function validDomainPattern(input: string): boolean {
  const name = input.toLowerCase().replace(/^\*\./, "");
  if (name === "" || name.length > 253 || name.includes("*")) return false;
  return name
    .split(".")
    .every(
      (label) =>
        label.length >= 1 &&
        label.length <= 63 &&
        !label.startsWith("-") &&
        !label.endsWith("-") &&
        /^[a-z0-9_-]+$/.test(label),
    );
}

export function looksPrivate(cidr: string): boolean {
  return (
    /^(10\.|127\.|169\.254\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.)/.test(cidr) ||
    /^(fc|fd|fe80)/i.test(cidr)
  );
}

export function parsePorts(text: string): number[] | null {
  const parts = text.split(/[,，\s]+/).filter(Boolean);
  const out = parts.map(Number);
  return out.every((p) => Number.isInteger(p) && p >= 1 && p <= 65535) && out.length <= 32
    ? out
    : null;
}
