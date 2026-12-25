import type { SVGProps } from "react";

import { cn } from "~/lib/utils";

type VendorKey =
  | "anthropic"
  | "openai"
  | "google"
  | "bedrock"
  | "azure"
  | "deepseek"
  | "xai"
  | "github"
  | "cursor"
  | "opencode"
  | "docker"
  | "k8s"
  | "mistral"
  | "openrouter"
  | "ollama"
  | "qwen";

const VENDOR_ALIASES: Array<[RegExp, VendorKey]> = [
  [/claude|anthropic/i, "anthropic"],
  [/openai|codex|chatgpt|gpt/i, "openai"],
  [/gemini|google|vertex|antigravity/i, "google"],
  [/bedrock|aws/i, "bedrock"],
  [/azure/i, "azure"],
  [/deepseek/i, "deepseek"],
  [/xai|grok/i, "xai"],
  [/github|copilot/i, "github"],
  [/cursor/i, "cursor"],
  [/opencode|magpie/i, "opencode"],
  [/docker/i, "docker"],
  [/k8s|kubernetes/i, "k8s"],
  [/mistral/i, "mistral"],
  [/openrouter/i, "openrouter"],
  [/ollama/i, "ollama"],
  [/qwen|dashscope|aliyun/i, "qwen"],
];

export function resolveVendorKey(hint?: string | null): VendorKey | null {
  if (!hint) return null;
  for (const [pattern, key] of VENDOR_ALIASES) {
    if (pattern.test(hint)) return key;
  }
  return null;
}

function VendorGlyph({
  vendor,
  className,
  ...props
}: { vendor: VendorKey } & SVGProps<SVGSVGElement>) {
  const shared = cn("size-3.5 shrink-0", className);
  switch (vendor) {
    case "anthropic":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            d="M5.7 2.5L2 13.5h2.1l.8-2.5h3.2l.8 2.5H11L7.3 2.5H5.7zm-.1 6.7l.9-3 .9 3H5.6zM10.4 2.5l3.6 11h-2l-3.6-11h2z"
            fill="currentColor"
          />
        </svg>
      );
    case "openai":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            d="M8 1.8a3.2 3.2 0 0 1 2.9 1.8A3.2 3.2 0 0 1 13.8 7a3.2 3.2 0 0 1-.8 3.2 3.2 3.2 0 0 1-2.1 4 3.2 3.2 0 0 1-3.8-.5 3.2 3.2 0 0 1-4.1-1.3 3.2 3.2 0 0 1 .4-3.7 3.2 3.2 0 0 1 .9-4.1A3.2 3.2 0 0 1 8 1.8z"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinejoin="round"
          />
          <circle cx="8" cy="8" r="1.8" stroke="currentColor" strokeWidth="1.4" />
        </svg>
      );
    case "google":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            d="M13.5 8.1c0-.4 0-.8-.1-1.1H8v2.2h3.1c-.1.7-.6 1.4-1.3 1.8v1.5h2.1c1.2-1.1 1.6-2.7 1.6-4.4z"
            fill="currentColor"
          />
          <path
            d="M8 13.8c1.6 0 2.9-.5 3.9-1.4l-2.1-1.5c-.5.4-1.1.6-1.8.6-1.4 0-2.6-.9-3-2.2H2.8v1.5A5.8 5.8 0 0 0 8 13.8zM5 9.3a3.5 3.5 0 0 1 0-2.6V5.2H2.8a5.8 5.8 0 0 0 0 5.6L5 9.3zM8 4.5c.9 0 1.6.3 2.2.9l1.7-1.7A5.8 5.8 0 0 0 2.8 5.2L5 6.7c.4-1.3 1.6-2.2 3-2.2z"
            fill="currentColor"
            fillOpacity="0.82"
          />
        </svg>
      );
    case "bedrock":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            d="M8 2L2.5 5v6L8 14l5.5-3V5L8 2z"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinejoin="round"
          />
          <path d="M2.5 5L8 8m5.5-3L8 8m0 0v6" stroke="currentColor" strokeWidth="1.4" />
        </svg>
      );
    case "azure":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            d="M7.1 2.5L2.2 12.8h3.1l2.8-6.1 2.3 4.3-3.6.7 1.2 1.8h5.8L9 2.5H7.1z"
            fill="currentColor"
          />
        </svg>
      );
    case "deepseek":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            d="M3 10.2c1.2 1.8 3.2 2.6 5.5 2.4 2.8-.2 4.8-2.2 4.8-4.7 0-2.1-1.6-3.7-3.8-3.7-1.7 0-3.1.9-3.7 2.3-.7-.4-1.7-.4-2.4.2-.8.7-.9 2.2-.4 3.5z"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinejoin="round"
          />
          <circle cx="9.6" cy="7.2" r="0.9" fill="currentColor" />
        </svg>
      );
    case "xai":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            d="M3 3l10 10M13 3L3 13"
            stroke="currentColor"
            strokeWidth="1.7"
            strokeLinecap="square"
          />
        </svg>
      );
    case "github":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            fillRule="evenodd"
            clipRule="evenodd"
            d="M8 1.8a6.2 6.2 0 0 0-2 12.1c.3.1.4-.1.4-.3v-1.2c-1.7.4-2.1-.7-2.1-.7-.3-.7-.7-.9-.7-.9-.6-.4 0-.4 0-.4.6.1 1 .7 1 .7.6 1 1.5.7 1.9.5.1-.4.2-.7.4-.9-1.4-.2-2.8-.7-2.8-3.1 0-.7.2-1.2.7-1.7-.1-.2-.3-.8.1-1.7 0 0 .5-.2 1.7.7a6 6 0 0 1 3.1 0c1.2-.8 1.7-.7 1.7-.7.3.9.1 1.5.1 1.7.4.5.7 1 .7 1.7 0 2.4-1.5 2.9-2.8 3.1.2.2.4.6.4 1.2v1.7c0 .2.1.4.4.3A6.2 6.2 0 0 0 8 1.8z"
            fill="currentColor"
          />
        </svg>
      );
    case "cursor":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            d="M3.2 2.2l9.6 5.2-4.4 1.3-1.6 4.6-3.6-11.1z"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinejoin="round"
          />
        </svg>
      );
    case "opencode":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <rect x="2.5" y="2.5" width="11" height="11" stroke="currentColor" strokeWidth="1.5" />
          <rect x="5.5" y="5.5" width="5" height="5" fill="currentColor" />
        </svg>
      );
    case "docker":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            d="M4.5 6.5h2v2h-2v-2zm2.5 0h2v2H7v-2zm2.5 0h2v2h-2v-2zM7 4h2v2H7V4zM2.2 9.2h10.4c.5-.6.9-1.1 1.4-1-.1 2.7-1.9 4.5-5.6 4.5-3.4 0-5.8-1.3-6.2-3.5z"
            fill="currentColor"
          />
        </svg>
      );
    case "k8s":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <polygon
            points="8,1.8 13.2,4.4 14.3,10 10.6,14 5.4,14 1.7,10 2.8,4.4"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinejoin="round"
          />
          <circle cx="8" cy="8" r="2" stroke="currentColor" strokeWidth="1.4" />
        </svg>
      );
    case "mistral":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            d="M2.5 3.5h2.5V6H2.5V3.5zm8.5 0h2.5V6H11V3.5zM2.5 6.8h5v2.4h-5V6.8zm6 0h5v2.4h-5V6.8zM2.5 10h2.5v2.5H2.5V10zm4.2 0h2.6v2.5H6.7V10zm4.3 0h2.5v2.5H11V10z"
            fill="currentColor"
          />
        </svg>
      );
    case "openrouter":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <circle cx="3.2" cy="8" r="1.5" fill="currentColor" />
          <circle cx="12.8" cy="4" r="1.5" fill="currentColor" />
          <circle cx="12.8" cy="12" r="1.5" fill="currentColor" />
          <path
            d="M4.7 8h2.5l4.2-3.4M7.2 8l4.2 3.4"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinecap="round"
          />
        </svg>
      );
    case "ollama":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            d="M5 3.5c0-1 1-1.3 1.4-.4l.6 1.5h2l.6-1.5c.4-.9 1.4-.6 1.4.4V6c1.1.7 1.7 1.8 1.7 3.2 0 2.5-2.1 4.3-4.7 4.3s-4.7-1.8-4.7-4.3c0-1.4.6-2.5 1.7-3.2V3.5z"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinejoin="round"
          />
          <circle cx="6.5" cy="8.7" r="0.8" fill="currentColor" />
          <circle cx="9.5" cy="8.7" r="0.8" fill="currentColor" />
        </svg>
      );
    case "qwen":
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={shared} {...props}>
          <path
            d="M8 2.2L13 5.1v5.8L8 13.8 3 10.9V5.1L8 2.2z"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinejoin="round"
          />
          <path d="M8 5.2L10.6 8 8 10.8 5.4 8 8 5.2z" fill="currentColor" />
        </svg>
      );
  }
}

export function VendorLogo({ vendor, className }: { vendor?: string | null; className?: string }) {
  const key = resolveVendorKey(vendor);
  if (!key) return null;
  return <VendorGlyph vendor={key} className={className} />;
}
