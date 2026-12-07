import { describe, expect, it } from "vite-plus/test";

import { classifyTarget, looksPrivate, parsePorts } from "~/features/config/egress";
import { arb, forAll } from "~/test/proptest";

const VALID_LABEL_CHARS = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-";
const VALID_EDGE_CHARS = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_";
const HEX_CHARS = "0123456789abcdefABCDEF";

const validLabelArb = arb.oneOf(
  // Single-char non-hyphen label (letters, digits, underscore)
  arb.string({ minLength: 1, maxLength: 1, alphabet: VALID_EDGE_CHARS }),
  // Standard multi-char label (1..63 chars, no leading/trailing hyphen)
  arb.map(
    arb.tuple(
      arb.string({ minLength: 1, maxLength: 1, alphabet: VALID_EDGE_CHARS }),
      arb.string({ minLength: 0, maxLength: 20, alphabet: VALID_LABEL_CHARS }),
      arb.string({ minLength: 1, maxLength: 1, alphabet: VALID_EDGE_CHARS }),
    ),
    ([first, mid, last]) => `${first}${mid}${last}`,
  ),
  // Underscore DNS label (e.g. _dmarc, _acme-challenge)
  arb.map(
    arb.string({ minLength: 1, maxLength: 12, alphabet: "abcdefghijklmnopqrstuvwxyz0123456789_" }),
    (rest) => `_${rest}`,
  ),
  // Punycode label (xn--...)
  arb.map(
    arb.string({ minLength: 2, maxLength: 12, alphabet: "abcdefghijklmnopqrstuvwxyz0123456789" }),
    (body) => `xn--${body}`,
  ),
);

const validDomainArb = arb.filter(
  arb.map(
    arb.tuple(arb.boolean(), arb.array(validLabelArb, { minLength: 1, maxLength: 5 })),
    ([wildcard, labels]) => {
      const joined = labels.join(".");
      return wildcard ? `*.${joined}` : joined;
    },
  ),
  (d) => {
    const bare = d.replace(/^\*\./, "");
    // Exclude strings that match the IPv4 regex so we verify valid non-IPv4 domains cleanly.
    return bare.length <= 253 && !/^(\d{1,3}\.){3}\d{1,3}$/.test(bare);
  },
);

const validIpv4CidrArb = arb.map(
  arb.tuple(
    arb.integer(0, 255),
    arb.integer(0, 255),
    arb.integer(0, 255),
    arb.integer(0, 255),
    arb.option(arb.integer(0, 32), 0.4),
  ),
  ([a, b, c, d, bits]) =>
    bits === undefined ? `${a}.${b}.${c}.${d}` : `${a}.${b}.${c}.${d}/${bits}`,
);

const validIpv6CidrArb = arb.map(
  arb.tuple(
    arb.array(arb.string({ minLength: 1, maxLength: 4, alphabet: HEX_CHARS }), {
      minLength: 2,
      maxLength: 8,
    }),
    arb.boolean(),
    arb.option(arb.integer(0, 128), 0.4),
  ),
  ([groups, compressed, bits]) => {
    const body = compressed ? `${groups[0]}::${groups.slice(1).join(":")}` : groups.join(":");
    return bits === undefined ? body : `${body}/${bits}`;
  },
);

const separatorArb = arb.constantFrom(",", "，", " ", "  ", "\t", "\n", ", ", "， ", " , ");

describe("egress validators property tests (F10)", () => {
  it("classifyTarget is total, deterministic, and whitespace-invariant over arbitrary strings", () => {
    const wsArb = arb.string({ minLength: 0, maxLength: 3, alphabet: " \t\n" });
    forAll(
      arb.tuple(wsArb, arb.string({ minLength: 0, maxLength: 40 }), wsArb),
      ([pre, raw, post]) => {
        const res = classifyTarget(raw);
        expect(res === "domain" || res === "cidr" || res === null).toBe(true);
        expect(classifyTarget(`${pre}${raw}${post}`)).toBe(res);
      },
      { numRuns: 300, seed: 201 },
    );
  });

  it("classifyTarget always classifies valid IPv4 & IPv4 CIDRs as 'cidr' (mutually exclusive from 'domain')", () => {
    forAll(
      validIpv4CidrArb,
      (v) => {
        expect(classifyTarget(v)).toBe("cidr");
      },
      { numRuns: 250, seed: 202 },
    );
  });

  it("classifyTarget rejects out-of-range IPv4 octets (>255) and masks (>32)", () => {
    const badOctetArb = arb.map(
      arb.tuple(
        arb.integer(0, 3),
        arb.integer(256, 999),
        arb.integer(0, 255),
        arb.integer(0, 255),
        arb.integer(0, 255),
        arb.option(arb.integer(0, 32), 0.5),
      ),
      ([pos, bad, o1, o2, o3, bits]) => {
        const octets = [o1, o2, o3];
        octets.splice(pos, 0, bad);
        const ip = octets.join(".");
        return bits === undefined ? ip : `${ip}/${bits}`;
      },
    );
    const badMaskArb = arb.map(
      arb.tuple(
        arb.integer(0, 255),
        arb.integer(0, 255),
        arb.integer(0, 255),
        arb.integer(0, 255),
        arb.integer(33, 99),
      ),
      ([a, b, c, d, bits]) => `${a}.${b}.${c}.${d}/${bits}`,
    );

    forAll(
      arb.oneOf(badOctetArb, badMaskArb),
      (bad) => {
        expect(classifyTarget(bad)).toBeNull();
      },
      { numRuns: 200, seed: 203 },
    );
  });

  it("classifyTarget always classifies valid IPv6 / IPv6 CIDRs as 'cidr'", () => {
    forAll(
      validIpv6CidrArb,
      (v) => {
        expect(classifyTarget(v)).toBe("cidr");
      },
      { numRuns: 200, seed: 204 },
    );
  });

  it("classifyTarget accepts all valid domains (including underscores, punycode xn--, wildcards, mixed case)", () => {
    forAll(
      validDomainArb,
      (domain) => {
        expect(classifyTarget(domain)).toBe("domain");
        expect(classifyTarget(domain.toLowerCase())).toBe("domain");
        expect(classifyTarget(domain.toUpperCase())).toBe("domain");
      },
      { numRuns: 300, seed: 205 },
    );
  });

  it("classifyTarget rejects malformed domains (overlong labels, leading/trailing hyphen, inner wildcard, trailing dot)", () => {
    const invalidDomainArb = arb.oneOf(
      // Label > 63 chars
      arb.map(arb.integer(64, 80), (n) => `${"a".repeat(n)}.example.com`),
      // Total > 253 chars (63*4 + 4 dots + >=1 = >=257)
      arb.map(
        arb.integer(1, 20),
        (extra) =>
          `${"a".repeat(63)}.${"b".repeat(63)}.${"c".repeat(63)}.${"d".repeat(63)}.${"e".repeat(extra)}`,
      ),
      // Leading hyphen in label
      arb.map(validDomainArb, (d) => `-${d.replace(/^\*\./, "")}`),
      // Trailing hyphen in label
      arb.map(validDomainArb, (d) => `${d.replace(/^\*\./, "")}-`),
      // Inner wildcard
      arb.map(validLabelArb, (l) => `${l}.*.example.com`),
      // Bare wildcard or trailing dot
      arb.constantFrom("*.", "*", "example.com.", ".example.com", "a..b.com", "bad host.com"),
    );

    forAll(
      invalidDomainArb,
      (bad) => {
        expect(classifyTarget(bad)).toBeNull();
      },
      { numRuns: 200, seed: 206 },
    );
  });

  it("looksPrivate accurately identifies private IPv4/IPv6 ranges and leaves public ranges unflagged", () => {
    const privateArb = arb.oneOf(
      arb.map(
        arb.tuple(arb.integer(0, 255), arb.integer(0, 255), arb.integer(0, 255)),
        ([b, c, d]) => `10.${b}.${c}.${d}`,
      ),
      arb.map(
        arb.tuple(arb.integer(0, 255), arb.integer(0, 255), arb.integer(0, 255)),
        ([b, c, d]) => `127.${b}.${c}.${d}`,
      ),
      arb.map(arb.tuple(arb.integer(0, 255), arb.integer(0, 255)), ([c, d]) => `169.254.${c}.${d}`),
      arb.map(arb.tuple(arb.integer(0, 255), arb.integer(0, 255)), ([c, d]) => `192.168.${c}.${d}`),
      arb.map(
        arb.tuple(arb.integer(16, 31), arb.integer(0, 255), arb.integer(0, 255)),
        ([b, c, d]) => `172.${b}.${c}.${d}`,
      ),
      arb.map(arb.constantFrom("fc", "fd", "FC", "FD", "fe80", "FE80"), (p) => `${p}::/16`),
    );
    const publicArb = arb.oneOf(
      arb.map(
        arb.tuple(arb.integer(0, 15), arb.integer(0, 255), arb.integer(0, 255)),
        ([b, c, d]) => `172.${b}.${c}.${d}`,
      ),
      arb.map(
        arb.tuple(arb.integer(32, 255), arb.integer(0, 255), arb.integer(0, 255)),
        ([b, c, d]) => `172.${b}.${c}.${d}`,
      ),
      arb.map(arb.tuple(arb.integer(0, 255), arb.integer(0, 255)), ([c, d]) => `203.0.${c}.${d}`),
      arb.map(arb.tuple(arb.integer(0, 255), arb.integer(0, 255)), ([c, d]) => `8.8.${c}.${d}`),
    );

    forAll(privateArb, (cidr) => expect(looksPrivate(cidr)).toBe(true), {
      numRuns: 150,
      seed: 207,
    });
    forAll(publicArb, (cidr) => expect(looksPrivate(cidr)).toBe(false), {
      numRuns: 150,
      seed: 208,
    });
  });

  it("parsePorts round-trips 0..32 valid ports across [,，\\s] separators and rejects >32 or out-of-range ports", () => {
    const validPortArb = arb.integer(1, 65535);
    forAll(
      arb.tuple(
        arb.array(validPortArb, { minLength: 0, maxLength: 32 }),
        arb.array(separatorArb, { minLength: 1, maxLength: 33 }),
        arb.option(separatorArb, 0.5),
        arb.option(separatorArb, 0.5),
      ),
      ([ports, seps, lead, trail]) => {
        let joined = lead ?? "";
        for (let i = 0; i < ports.length; i++) {
          if (i > 0) joined += seps[i % seps.length]!;
          joined += String(ports[i]);
        }
        joined += trail ?? "";
        expect(parsePorts(joined)).toEqual(ports);
      },
      { numRuns: 250, seed: 209 },
    );

    // > 32 valid ports -> null
    forAll(
      arb.array(validPortArb, { minLength: 33, maxLength: 48 }),
      (tooMany) => {
        expect(parsePorts(tooMany.join(", "))).toBeNull();
      },
      { numRuns: 80, seed: 210 },
    );

    // Out-of-range, non-integer, or non-numeric entries -> null
    const badPortTokenArb = arb.oneOf(
      arb.constant("0"),
      arb.map(arb.integer(-1000, -1), String),
      arb.map(arb.integer(65536, 999999), String),
      arb.map(arb.tuple(arb.integer(1, 65534), arb.integer(1, 9)), ([a, b]) => `${a}.${b}`),
      arb.constantFrom("http", "https", "80/tcp", "NaN", "Infinity"),
    );
    forAll(
      arb.tuple(
        arb.array(validPortArb, { minLength: 0, maxLength: 10 }),
        badPortTokenArb,
        separatorArb,
      ),
      ([valid, bad, sep]) => {
        const tokens = [...valid.map(String), bad];
        expect(parsePorts(tokens.join(sep))).toBeNull();
      },
      { numRuns: 200, seed: 211 },
    );
  });
});
