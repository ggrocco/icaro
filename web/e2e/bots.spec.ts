import { execFileSync } from "node:child_process";
import { resolve } from "node:path";
import { expect, test, type Page } from "@playwright/test";

// Phase 22: the Bots page creates, edits, pauses, archives and deletes a
// bot, and holds its conversation. The bot is paused while it is messaged,
// so its deliveries stay queued and no turn runs: cancel, retry and
// closing a thread do not depend on what an agent answers.

const bin = process.env.ICARO_BIN ?? resolve(process.cwd(), "../bin/icaro");
const cli = (args: string[]) =>
  execFileSync(bin, args, { env: { ...process.env, ICARO_HOME: process.env.ICARO_E2E_HOME!, ICARO_PASSWORD: "e2e-password" } }).toString();

async function login(page: Page) {
  await page.goto("/ui/");
  await page.getByLabel("API token").fill(process.env.ICARO_E2E_TOKEN!);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("navigation", { name: "Main" })).toBeVisible();
}

test("the bots page manages a bot, its threads and its inbox", async ({ page }) => {
  page.on("dialog", (d) => d.accept());
  await login(page);
  await page.getByRole("link", { name: "Bots" }).click();
  await page.getByRole("button", { name: "New bot" }).click();
  const form = page.getByRole("form", { name: "New bot" });
  await form.getByLabel(/^Name/).fill("e2e-helper");
  await form.getByLabel("Display name").fill("Helper");
  await form.getByLabel("Description", { exact: true }).fill("Answers e2e questions");
  await form.getByRole("button", { name: "Create bot" }).click();
  await expect(page).toHaveURL(/#\/bots\/e2e-helper$/);
  await expect(page.getByRole("heading", { name: /Helper/ })).toBeVisible();

  const edit = page.getByRole("form", { name: "Edit e2e-helper" });
  await page.getByRole("button", { name: "Edit" }).click();
  await edit.getByLabel("Description", { exact: true }).fill("Answers questions about the e2e suite");
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  expect(cli(["bot", "show", "e2e-helper"])).toContain("Answers questions about the e2e suite");

  // Paused, the bot claims nothing: a message waits queued.
  await page.getByRole("button", { name: "Pause" }).click();
  await expect(page.getByText("This bot is paused")).toBeVisible();
  await page.getByLabel("Message to Helper").fill("What changed in the suite?");
  await page.getByRole("button", { name: "Send" }).click();
  const log = page.getByRole("list", { name: "Conversation" });
  const first = log.getByRole("listitem").filter({ hasText: "What changed in the suite?" }).first();
  await expect(first).toContainText("e2e");
  await expect(first.locator(".badge")).toHaveText("queued");
  await first.getByRole("button", { name: "Cancel" }).click();
  await expect(first.locator(".badge")).toHaveText("cancelled");
  await first.getByRole("button", { name: "Retry" }).click();
  await expect(log.getByRole("listitem").filter({ hasText: "What changed in the suite?" })).toHaveCount(2);
  await expect(log.locator(".badge.queued")).toHaveCount(1);
  await expect(page.getByRole("region", { name: "Inbox" }).getByRole("row")).toHaveCount(3);

  // A new thread opens with its first message; closing it cancels what
  // is queued there and takes no retry.
  await page.getByRole("button", { name: "New thread" }).click();
  await page.getByLabel("Thread title").fill("Flaky test");
  await page.getByLabel("Message to Helper").fill("Look at the flaky test");
  await page.getByRole("button", { name: "Send" }).click();
  await expect(page.getByRole("heading", { name: "Flaky test" })).toBeVisible();
  await expect(page.getByRole("navigation", { name: "Threads" }).getByRole("link", { name: /Flaky test/ })).toHaveAttribute(
    "aria-current",
    "page",
  );
  await page.getByRole("button", { name: "Close thread" }).click();
  await expect(page.getByText("This thread is closed.")).toBeVisible();
  await expect(log.locator(".badge.cancelled")).toHaveCount(1);
  await expect(log.getByRole("button", { name: "Retry" })).toHaveCount(0);

  await page.getByRole("button", { name: "Archive" }).click();
  await expect(page.getByText("archived and read-only")).toBeVisible();
  await expect(page.getByLabel("Message to Helper")).toHaveCount(0);
  await page.getByRole("button", { name: "Delete" }).click();
  await expect(page.getByRole("heading", { name: "Bots", exact: true })).toBeVisible();
  await page.getByLabel("Show archived bots").check();
  await expect(page.getByRole("link", { name: "Helper", exact: true })).toHaveCount(0);
});

// Phase 23: a bot with a computer shows its computer panel: its state,
// every thread's tabs and the browser log. Nothing here opens the screen,
// which would start the computer.
test("a bot's computer panel shows its state, tabs and browser log", async ({ page }) => {
  page.on("dialog", (d) => d.accept());
  await login(page);
  await page.getByRole("link", { name: "Bots" }).click();
  await page.getByRole("button", { name: "New bot" }).click();
  const form = page.getByRole("form", { name: "New bot" });
  await form.getByLabel(/^Name/).fill("e2e-scout");
  await form.getByLabel("Computer").selectOption("web");
  await form.getByRole("button", { name: "Create bot" }).click();
  await expect(page).toHaveURL(/#\/bots\/e2e-scout$/);
  expect(cli(["bot", "show", "e2e-scout"])).toContain("computer:     web");

  const panel = page.getByRole("region", { name: "Computer" });
  await expect(panel.locator(".badge").first()).toHaveText("stopped");
  await expect(panel.getByText("No tabs: the bot has not opened a page.")).toBeVisible();
  await expect(panel.getByText("The browser log is empty.")).toBeVisible();
  await expect(panel.getByRole("button", { name: "Stop" })).toBeDisabled();
  await expect(panel.getByRole("button", { name: "Show the screen" })).toBeEnabled();
  await expect(panel.getByRole("group", { name: "Takeover" })).toHaveCount(0);
  await panel.getByRole("button", { name: "Reset" }).click();
  await expect(panel.locator(".badge").first()).toHaveText("stopped");

  // Without a computer, the panel goes.
  await page.getByRole("button", { name: "Edit" }).click();
  const edit = page.getByRole("form", { name: "Edit e2e-scout" });
  await edit.getByLabel("Computer").selectOption("");
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  await expect(page.getByRole("region", { name: "Computer" })).toHaveCount(0);
  expect(cli(["bot", "show", "e2e-scout"])).toContain("computer:     -");
  cli(["bot", "rm", "e2e-scout", "--yes"]);
});
