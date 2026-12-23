import { execFileSync } from "node:child_process";
import { resolve } from "node:path";
import { expect, test, type Page } from "@playwright/test";

// Phase 21: the Vault page lists entries and grants without values, and
// filters the audit. Phase 20: a session without a desktop is refused.

const bin = process.env.ICARO_BIN ?? resolve(process.cwd(), "../bin/icaro");
const cli = (args: string[], input?: string) =>
  execFileSync(bin, args, {
    env: { ...process.env, ICARO_HOME: process.env.ICARO_E2E_HOME!, ICARO_PASSWORD: "e2e-password" },
    input,
  }).toString();

async function login(page: Page) {
  await page.goto("/ui/");
  await page.getByLabel("API token").fill(process.env.ICARO_E2E_TOKEN!);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("navigation", { name: "Main" })).toBeVisible();
}

test("the vault page shows entries, grants and the audit, never a value", async ({ page }) => {
  cli(["vault", "set", "e2e-login", "--kind", "login", "--url", "https://example.com", "--field", "username=bot"], "s3cret-e2e-value\n");
  cli(["vault", "grant", "e2e-login", "--profile", "assistant-e2e"]);
  await login(page);
  await page.getByRole("link", { name: "Vault" }).click();
  const row = page.getByRole("row", { name: /^e2e-login https/ });
  await expect(row).toContainText("https://example.com");
  await expect(row).toContainText("password");
  await expect(row).toContainText("assistant-e2e");
  await expect(page.locator("body")).not.toContainText("s3cret-e2e-value");

  await page.getByLabel("Action").selectOption("grant");
  const audit = page.getByRole("region", { name: "Audit" });
  await expect(audit.getByRole("cell", { name: "grant", exact: true }).first()).toBeVisible();
  await expect(audit.getByRole("cell", { name: "set", exact: true })).toHaveCount(0);
});

test("the desktop page of a session without a desktop reports the refusal", async ({ page }) => {
  await login(page);
  await page.goto("/ui/#/sessions/no-such-session/desktop");
  await expect(page.getByRole("heading", { name: "Session desktop" })).toBeVisible();
  // The page's own status, not a notice in the shell (an update, say).
  await expect(page.getByRole("status").filter({ hasText: /refused or lost/ })).toBeVisible();
  await expect(page.getByRole("button", { name: "Take control" })).toBeDisabled();
  await expect(page.getByRole("button", { name: "Reconnect" })).toBeVisible();
});
