import { expect } from "@playwright/test";

import { recoveryStatePath, test } from "./memberRecoveryFixtures";
import {
  closeClientPage,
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
  "M2 rebuild checks run only on development or test hosts",
);
test.setTimeout(900_000);

const sessionFiles = "find ~/.codex/sessions ~/.claude/projects -type f 2>/dev/null | wc -l";
const refCount = "git for-each-ref | wc -l";

test("rebuild keeps the conversation and workspace (M2 E2)", async ({ client, recovery }) => {
  test.skip(
    !recovery.providers.length,
    "Set E2E_MODEL_PROVIDERS to a private JSON file with a real model provider; prepare only supplies a fake provider",
  );
  const page = client.page;
  const reply = marker("REBUILDREPLY");
  await runTerminalCommand(
    page,
    "git init -q && git -c user.email=e2e@opengent.local -c user.name=e2e commit -q --allow-empty -m init",
    marker("GITINIT"),
  );
  await page.getByRole("button", { name: "Toggle terminal drawer" }).click();
  await pickModel(page, recovery.providers[0]!);
  await send(page, replyPrompt(reply));
  await expect(page).toHaveURL(threadURL, { timeout: 60_000 });
  await waitReply(page, reply);
  const url = page.url();

  const content = marker("REBUILDWORKSPACE");
  const file = `rebuild-${content}.txt`;
  await runTerminalCommand(page, `printf '%s' '${content}' > '${file}'`, marker("FILECREATED"));
  await runTerminalCommand(
    page,
    `for i in $(seq 60); do [ "$(${refCount})" -ge 2 ] && [ "$(${sessionFiles})" -ge 1 ] && break; sleep 1; done; ` +
      `[ "$(${refCount})" -ge 2 ] && [ "$(${sessionFiles})" -ge 1 ] && ${refCount} > .og-rebuild-refs && ${sessionFiles} > .og-rebuild-sessions`,
    marker("CHECKPOINTSEEN"),
  );
  // Drawer state persists per thread; close it so the reopened helper toggle opens rather than closes it.
  await page.getByRole("button", { name: "Toggle terminal drawer" }).click();
  await closeClientPage(page);

  const rebuilt = await recovery.api
    .call<{ instance: { id: string }; operation: { id: string; status: string } }>(
      `/instances/${recovery.instanceID}:rebuild`,
      "POST",
      {},
      "member",
    )
    .catch((error: unknown) => {
      if (error instanceof Error && "status" in error && error.status === 503) {
        test.skip(
          true,
          "Rebuild returned HTTP 503 UNAVAILABLE; configure platform object storage for the pre-rebuild snapshot and restore",
        );
      }
      throw error;
    });
  expect(rebuilt.instance.id).toBe(recovery.instanceID);
  await recovery.api.waitOperation(rebuilt.operation);
  await recovery.api.waitState(recovery.instanceID, "running");

  const reopened = await client.reopen();
  await enter(reopened, recovery.instanceID);
  await reopened.goto(url);
  await expect(composer(reopened)).toBeVisible({ timeout: 60_000 });
  await waitReply(reopened, reply);
  await expect(reopened).toHaveURL(url);
  await runTerminalCommand(
    reopened,
    `test "$(cat '${file}')" = '${content}'`,
    marker("FILERESTORED"),
  );
  await runTerminalCommand(
    reopened,
    `test "$(${refCount})" = "$(cat .og-rebuild-refs)" && test "$(${sessionFiles})" = "$(cat .og-rebuild-sessions)"`,
    marker("CHECKPOINTSRESTORED"),
  );
});
