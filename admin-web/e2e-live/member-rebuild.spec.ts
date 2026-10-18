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

// M2 E2 uses a real Runtime and model, selected only by the manual E2E_M3 entry point.
test.skip(!recoveryStatePath, "E2E_STATE_FILE is not set");
test.skip(
  process.env.GITHUB_ACTIONS === "true",
  "M2 rebuild checks run only on development or test hosts",
);
test.setTimeout(900_000);

// §5.3.7 rebuild recovery: thread history, Workspace files, T3 checkpoints (hidden git refs in the
// workspace repository) and Agent CLI sessions (what `codex resume` / `claude --resume` read) survive.
const sessionFiles = "find ~/.codex/sessions ~/.claude/projects -type f 2>/dev/null | wc -l";
const refCount = "git for-each-ref | wc -l";

test("rebuild keeps the conversation and workspace (M2 E2)", async ({ client, recovery }) => {
  test.skip(
    !recovery.providers.length,
    "Set E2E_MODEL_PROVIDERS to a private JSON file with a real model provider; prepare only supplies a fake provider",
  );
  // The client fixture enters a new workspace; recovery registers and purges its instance.
  const page = client.page;
  const reply = marker("REBUILDREPLY");
  // A git repository lets T3 record the turn's checkpoint as a hidden ref.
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

  // Keep the file marker distinct so terminal output cannot satisfy the reply assertion.
  const content = marker("REBUILDWORKSPACE");
  const file = `rebuild-${content}.txt`;
  await runTerminalCommand(page, `printf '%s' '${content}' > '${file}'`, marker("FILECREATED"));
  // Wait for the turn's checkpoint ref and the agent's session file, then remember both counts.
  await runTerminalCommand(
    page,
    `for i in $(seq 60); do [ "$(${refCount})" -ge 2 ] && [ "$(${sessionFiles})" -ge 1 ] && break; sleep 1; done; ` +
      `[ "$(${refCount})" -ge 2 ] && [ "$(${sessionFiles})" -ge 1 ] && ${refCount} > .og-rebuild-refs && ${sessionFiles} > .og-rebuild-sessions`,
    marker("CHECKPOINTSEEN"),
  );
  // The drawer state is remembered per thread; close it so the reopened page starts closed and the
  // terminal helper's toggle opens it rather than closing it.
  await page.getByRole("button", { name: "Toggle terminal drawer" }).click();
  // Reopening a fresh page after rebuilding must load the persisted conversation.
  await closeClientPage(page);

  const rebuilt = await recovery.api
    .call<{ instance: { id: string }; operation: { id: string; status: string } }>(
      `/instances/${recovery.instanceID}:rebuild`,
      "POST",
      {},
      "member",
    )
    .catch((error: unknown) => {
      // The API helper exposes only the HTTP status, keeping response bodies private.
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
