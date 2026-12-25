import type { ClipboardEvent } from "react";

export function trimSupportUrl(raw: string): string {
  return raw.replace(/^\p{Z}+|\p{Z}+$/gu, "");
}

// external: Single-line inputs strip line breaks from pasted text before onChange.
export function handleSupportUrlPaste(
  event: ClipboardEvent<HTMLInputElement>,
  setSupportUrl: (value: string) => void,
) {
  const text = event.clipboardData.getData("text/plain");
  if (!/[\r\n]/.test(text)) return;
  event.preventDefault();
  const { value, selectionStart, selectionEnd } = event.currentTarget;
  setSupportUrl(
    value.slice(0, selectionStart ?? 0) + text + value.slice(selectionEnd ?? value.length),
  );
}

export function isValidSupportUrl(raw: string): boolean {
  if (/\p{Cc}/u.test(raw)) return false;
  const trimmed = trimSupportUrl(raw);
  if (trimmed === "") return true;

  // external: Go permits percent-encoded UTF-8 in the host but rejects escaped ASCII.
  const authority = /^https:\/\/([^/?#]+)/i.exec(trimmed)?.[1];
  if (
    !authority ||
    authority.endsWith(":") ||
    /[@\\\p{Z}`{}]|%[0-7]/u.test(authority) ||
    new TextEncoder().encode(trimmed).length > 512 ||
    /%(?![0-9a-f]{2})/iu.test(trimmed)
  ) {
    return false;
  }

  try {
    // external: Some URL parsers accept a leading Arabic number in a right-to-left label.
    if (/(^|[.。．｡])[\u0660-\u0669\u066b\u066c]/u.test(decodeURIComponent(authority)))
      return false;
    const parsed = new URL(trimmed);
    const host = parsed.hostname.replace(/\.$/, "");
    if (host.includes("%20") || host.split(".").includes("")) return false;
    // external: A Unicode root dot forces Chromium to run IDNA validation on ASCII hosts.
    if (/(^|\.)xn--/u.test(host)) {
      if (/(^|\.)xn--[^.]*-(\.|$)/u.test(host)) return false;
      if (new URL("https://" + host + "。").hostname !== host + ".") return false;
    }
    return (
      parsed.protocol === "https:" &&
      parsed.port !== "0" &&
      parsed.username === "" &&
      parsed.password === ""
    );
  } catch {
    return false;
  }
}
