import type { components } from "@opengent/sdk";

const ADJECTIVES = [
  "amber",
  "cedar",
  "cobalt",
  "coral",
  "crisp",
  "flint",
  "harbor",
  "ivory",
  "linden",
  "maple",
  "misty",
  "nordic",
  "ochre",
  "olive",
  "quartz",
  "river",
  "slate",
  "solar",
  "spruce",
  "stone",
] as const;

const NOUNS = [
  "anvil",
  "atlas",
  "bench",
  "bridge",
  "craft",
  "depot",
  "dock",
  "forge",
  "frame",
  "guild",
  "kiln",
  "loom",
  "mill",
  "node",
  "orbit",
  "pilot",
  "relay",
  "rover",
  "shelf",
  "studio",
] as const;

function randomIndex(max: number): number {
  if (typeof crypto !== "undefined" && typeof crypto.getRandomValues === "function") {
    const buf = new Uint32Array(1);
    crypto.getRandomValues(buf);
    return buf[0]! % max;
  }
  return Math.floor(Math.random() * max);
}

export function generateWorkspaceName(): string {
  const adj = ADJECTIVES[randomIndex(ADJECTIVES.length)]!;
  const noun = NOUNS[randomIndex(NOUNS.length)]!;
  const num = String(10 + randomIndex(90));
  return `${adj}-${noun}-${num}`;
}

export type CreateInstanceSnippets = {
  curl: string;
  ogctl: string;
};

function shellQuote(value: string): string {
  return `'${value.replaceAll("'", `'\\''`)}'`;
}

export function buildCreateInstanceSnippets(input: {
  tenant: string;
  body: components["schemas"]["CreateInstanceRequest"];
  origin?: string;
}): CreateInstanceSnippets {
  const origin =
    input.origin ??
    (typeof window !== "undefined" ? window.location.origin : "https://example.com");
  const url = `${origin.replace(/\/+$/, "")}/api/v1/instances`;
  const payload = JSON.stringify(input.body, null, 2);
  const compactPayload = JSON.stringify(input.body);

  const curl = [
    `curl -X POST ${shellQuote(url)} \\`,
    `  -H 'Authorization: Bearer <OPENGENT_TENANT_TOKEN>' \\`,
    `  -H ${shellQuote(`X-OpenGent-Tenant: ${input.tenant}`)} \\`,
    `  -H 'Content-Type: application/json' \\`,
    `  -H 'Idempotency-Key: <UUID>' \\`,
    `  -d ${shellQuote(payload)}`,
  ].join("\n");

  const ogctl = [
    `ogctl tenant call createInstance \\`,
    `  --tenant ${shellQuote(input.tenant)} \\`,
    `  --data ${shellQuote(compactPayload)}`,
  ].join("\n");

  return {
    curl,
    ogctl,
  };
}
