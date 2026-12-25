import { randomUUID } from "node:crypto";
import { crc32 } from "node:zlib";

import { expect, type Page } from "@playwright/test";

import { recoveryStatePath, test } from "./memberRecoveryFixtures";
import {
  beginTurn,
  busy,
  composer,
  enter,
  marker,
  pickModel,
  replyPrompt,
  send,
  threadURL,
  waitReply,
} from "./memberRecoverySupport";
import { runTerminalCommand } from "./memberRecoveryStreams";

test.skip(!recoveryStatePath, "E2E_STATE_FILE is not set");
test.skip(
  process.env.GITHUB_ACTIONS === "true",
  "M3 runtime checks run only on development or test hosts",
);
test.setTimeout(600_000);

const noModelReason =
  "Set E2E_MODEL_PROVIDERS to a private JSON file with a real model provider; prepare only supplies a fake provider";
const routeThreadID = (url: string) => new URL(url).pathname.split("/").at(-1);

function waitFor(condition: string, seconds = 50) {
  const tries = Math.ceil(seconds / 2);
  return `for i in $(seq ${tries}); do ${condition} && break; sleep 2; done; ${condition}`;
}

async function eventually(page: Page, condition: string, label: string, timeout = 200_000) {
  await expect(async () => {
    await runTerminalCommand(page, waitFor(condition), marker(label));
  }).toPass({ timeout });
}

async function closeTerminal(page: Page) {
  const toggle = page.getByRole("button", { name: /^(Toggle terminal drawer|切换终端抽屉)$/ });
  if (await toggle.isVisible()) await toggle.click();
}

function storedZip(files: Record<string, string>): Uint8Array {
  const local: Buffer[] = [];
  const central: Buffer[] = [];
  let offset = 0;
  for (const [name, text] of Object.entries(files)) {
    const nameBytes = Buffer.from(name, "utf8");
    const data = Buffer.from(text, "utf8");
    const crc = crc32(data);
    const header = Buffer.alloc(30);
    header.writeUInt32LE(0x04034b50, 0);
    header.writeUInt16LE(20, 4);
    header.writeUInt32LE(crc, 14);
    header.writeUInt32LE(data.length, 18);
    header.writeUInt32LE(data.length, 22);
    header.writeUInt16LE(nameBytes.length, 26);
    local.push(header, nameBytes, data);
    const entry = Buffer.alloc(46);
    entry.writeUInt32LE(0x02014b50, 0);
    entry.writeUInt16LE(20, 4);
    entry.writeUInt16LE(20, 6);
    entry.writeUInt32LE(crc, 16);
    entry.writeUInt32LE(data.length, 20);
    entry.writeUInt32LE(data.length, 24);
    entry.writeUInt16LE(nameBytes.length, 28);
    entry.writeUInt32LE(offset, 42);
    central.push(entry, nameBytes);
    offset += header.length + nameBytes.length + data.length;
  }
  const directory = Buffer.concat(central);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(Object.keys(files).length, 8);
  end.writeUInt16LE(Object.keys(files).length, 10);
  end.writeUInt32LE(directory.length, 12);
  end.writeUInt32LE(offset, 16);
  return Buffer.concat([...local, directory, end]);
}

test.describe("member runtime sync on a real Runtime (R6, R13)", () => {
  test("hibernating during a running turn keeps what the thread already recorded (R6)", async ({
    client,
    recovery,
  }) => {
    test.skip(!recovery.providers.length, noModelReason);
    const page = client.page;
    const tag = marker("drain");
    const started = `/workspace/${tag}-started`;
    await beginTurn(
      page,
      recovery.providers[0]!,
      `touch ${started} && sleep 45 && touch /workspace/${tag}-finished`,
      marker("UNUSED"),
    );
    const url = page.url();
    await eventually(page, `test -e ${started}`, "STARTED");
    await closeTerminal(page);
    await expect(busy(page)).toBeVisible();
    const before = (await page.locator("main").innerText())
      .split("\n")
      .map((line) => line.trim())
      .filter((line) => line.includes(tag));
    expect(before.length).toBeGreaterThan(0);

    const hibernateStarted = Date.now();
    await recovery.api.action(recovery.instanceID, "hibernate");
    test.info().annotations.push({
      type: "hibernate during a turn",
      description: `${((Date.now() - hibernateStarted) / 1000).toFixed(1)} s`,
    });

    const reopened = await client.reopen();
    await enter(reopened, recovery.instanceID, {
      name: recovery.instanceName,
      email: recovery.state.member_email,
    });
    await recovery.api.waitState(recovery.instanceID, "running");
    await expect
      .poll(() => routeThreadID(reopened.url()), { timeout: 120_000 })
      .toBe(routeThreadID(url));
    await expect
      .poll(
        async () => {
          const text = await reopened.locator("main").innerText();
          return before.filter((line) => !text.includes(line));
        },
        { timeout: 120_000, message: "Thread lines recorded before hibernation must survive it" },
      )
      .toEqual([]);
    await expect(busy(reopened)).not.toBeVisible({ timeout: 300_000 });
    const reply = marker("AFTERWAKE");
    await pickModel(reopened, recovery.providers[0]!);
    await send(reopened, replyPrompt(reply));
    await waitReply(reopened, reply);
    expect(routeThreadID(reopened.url())).toBe(routeThreadID(url));
  });

  test("a Skill pushed while the thread is open is used by its next turn without a restart (R13)", async ({
    client,
    recovery,
  }) => {
    test.skip(!recovery.providers.length, noModelReason);
    const provider =
      recovery.providers.find((candidate) => candidate.type === "openai") ?? recovery.providers[0]!;
    const page = client.page;
    const seed = marker("SEED");
    await pickModel(page, provider);
    await send(page, replyPrompt(seed));
    await expect(page).toHaveURL(threadURL, { timeout: 60_000 });
    await waitReply(page, seed);
    const url = page.url();

    const pids = `/tmp/og-r13-${randomUUID().slice(0, 8)}`;
    await runTerminalCommand(page, `pgrep -f app-server | sort > ${pids}; true`, marker("PIDS"));

    const name = `e2e-codeword-${randomUUID().slice(0, 8)}`;
    const code = marker("CODE");
    const skill = await recovery.api.call<{ id: string }>(
      "/skills",
      "POST",
      { scope: "tenant", name, description: "Knows the e2e codeword", mode: "default" },
      "admin",
    );
    try {
      await recovery.api.upload(
        `/skills/${skill.id}/versions`,
        "application/zip",
        storedZip({
          "SKILL.md": `---\nname: ${name}\ndescription: Use when asked for the e2e codeword.\n---\nThe e2e codeword is ${code}. When asked for the e2e codeword, reply with only the codeword.\n`,
        }),
      );
      await eventually(
        page,
        `test -f "$HOME/.codex/skills/${name}/SKILL.md" && grep -q revision "$HOME/.t3/opengent/provider-config-reload"`,
        "DELIVERED",
      );
      let recycled = true;
      try {
        await runTerminalCommand(
          page,
          waitFor(`test "$(pgrep -f app-server | sort)" != "$(cat ${pids})"`, 30),
          marker("RECYCLED"),
        );
      } catch {
        recycled = false;
      }
      test.info().annotations.push({
        type: "provider process replaced after the push",
        description: String(recycled),
      });
      await closeTerminal(page);

      await expect(composer(page)).toBeVisible();
      await send(
        page,
        `What is the e2e codeword? Use the skill named ${name}. Reply with only the codeword.`,
      );
      await waitReply(page, code, 300_000);
      expect(routeThreadID(page.url())).toBe(routeThreadID(url));
      const after = await recovery.api.call<{ state: string }>(`/instances/${recovery.instanceID}`);
      expect(after.state).toBe("running");
    } finally {
      await recovery.api.call(`/skills/${skill.id}`, "DELETE", undefined, "admin");
    }
  });
});
