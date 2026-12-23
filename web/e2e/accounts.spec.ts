import { execFileSync } from "node:child_process";
import { createHmac } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { expect, test, type Browser, type BrowserContext, type Page } from "@playwright/test";

// Phase 27's exit (ADR 0062), in Chromium with its virtual authenticator:
// a CTAP2 platform authenticator with user verification, driven over CDP.
// It runs a daemon of its own, because auth.mode is daemon-wide.
//
// An admin adds a user, who enrolls with a passkey and the authenticator
// app; the user signs in with the passkey, then with a recovery code plus
// a TOTP code; a pasted API token opens no session; failed sign-ins lock
// the account. Real passkeys in Chrome, Safari and Firefox are the manual
// half of the exit (blueprint/docs/phases/27-accounts.md).

// Each authenticator code is accepted once, so a test may wait for the
// next 30-second step.
test.describe.configure({ timeout: 180_000 });

const bin = process.env.ICARO_BIN ?? resolve(process.cwd(), "../bin/icaro");
let home = "";
let base = "";
let env: NodeJS.ProcessEnv = {};
const cli = (args: string[], input?: string) => execFileSync(bin, args, { env, input }).toString();

test.beforeAll(() => {
  home = mkdtempSync(join(tmpdir(), "icaro-e2e-accounts-"));
  const port = 19000 + Math.floor(Math.random() * 1000);
  env = { ...process.env, ICARO_HOME: home, ICARO_PASSWORD: "e2e-password", ICARO_CONFIG: "", ICARO_DAEMON__UI_LISTEN: `127.0.0.1:${port}` };
  mkdirSync(join(home, "config"), { recursive: true });
  writeFileSync(join(home, "config", "icaro.yaml"), ["version: 1", "auth:", "  mode: accounts", "previews:", "  enabled: false", ""].join("\n"));
  execFileSync(bin, ["init"], { env, stdio: "inherit" });
  execFileSync(bin, ["serve", "--background"], { env, stdio: "inherit" });
  base = new URL(cli(["ui", "--print"]).split("\n")[0].trim()).origin;
});

test.afterAll(() => {
  try {
    const pid = Number(readFileSync(join(home, "run", "icaro.pid"), "utf8").trim());
    if (pid > 0) process.kill(pid, "SIGTERM");
  } catch {
    // not running
  }
  rmSync(home, { recursive: true, force: true });
});

// totp is the RFC 6238 code (SHA-1, 6 digits) for a base32 secret and a
// 30-second step.
function totp(secret: string, step: number): string {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
  let bits = "";
  for (const c of secret.replace(/[\s=]/g, "").toUpperCase()) bits += alphabet.indexOf(c).toString(2).padStart(5, "0");
  const key = Buffer.from(bits.match(/.{8}/g)!.map((b) => parseInt(b, 2)));
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(step));
  const h = createHmac("sha1", key).update(counter).digest();
  const o = h[h.length - 1] & 0xf;
  return String((h.readUInt32BE(o) & 0x7fffffff) % 1_000_000).padStart(6, "0");
}

// Authenticator is one person's TOTP app. The daemon accepts a code for
// the step before or after now, and each step only once and in order, so
// next hands out the following step and waits only when it is further
// ahead than that.
class Authenticator {
  private last = -Infinity;
  constructor(readonly secret: string) {}
  async next(): Promise<string> {
    for (;;) {
      const now = Math.floor(Date.now() / 30_000);
      // The step before now is safe only if it does not lapse in transit.
      const earliest = Date.now() % 30_000 < 25_000 ? now - 1 : now;
      const step = Math.max(this.last + 1, earliest);
      if (step <= now + 1) {
        this.last = step;
        return totp(this.secret, step);
      }
      await new Promise((r) => setTimeout(r, 1000));
    }
  }
}

// device opens a browser context with a virtual platform authenticator
// that holds discoverable credentials and verifies its user.
async function device(browser: Browser): Promise<{ context: BrowserContext; page: Page; credentials: () => Promise<number> }> {
  const context = await browser.newContext();
  const page = await context.newPage();
  const cdp = await context.newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  const { authenticatorId } = await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: {
      protocol: "ctap2",
      transport: "internal",
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  });
  const credentials = async () => (await cdp.send("WebAuthn.getCredentials", { authenticatorId })).credentials.length;
  return { context, page, credentials };
}

// enroll opens an enrollment link and completes it: a passkey, then the
// authenticator app's code. It returns the app and the recovery codes.
async function enroll(page: Page, url: string, passkeyName: string): Promise<{ app: Authenticator; codes: string[] }> {
  await page.goto(url);
  await expect(page.getByRole("heading", { name: "Set up your account" })).toBeVisible();
  await page.getByLabel("Passkey name").fill(passkeyName);
  const app = new Authenticator((await page.getByLabel("Setup key").innerText()).replace(/\s/g, ""));
  await page.getByLabel("Code from the app").fill(await app.next());
  await page.getByRole("button", { name: "Create passkey and finish" }).click();
  await expect(page.getByRole("heading", { name: "Save your recovery codes" })).toBeVisible();
  const codes = await page.locator(".recovery-codes li code").allInnerTexts();
  await page.getByRole("button", { name: "I saved them" }).click();
  await expect(page.getByRole("navigation", { name: "Main" })).toBeVisible();
  return { app, codes };
}

async function signOut(page: Page) {
  await page.getByRole("button", { name: "Sign out" }).click();
  await expect(page.getByRole("heading", { name: "Sign in to Ícaro" })).toBeVisible();
}

// fallback signs in with a one-time code and an authenticator code.
async function fallback(page: Page, name: string, code: string, app: string) {
  const form = page.getByRole("form", { name: "Sign in with a one-time code" });
  if (!(await form.isVisible())) await page.getByRole("button", { name: "Use a one-time code instead" }).click();
  await form.getByLabel("User name", { exact: true }).fill(name);
  await form.getByRole("textbox", { name: /^One-time code/ }).fill(code);
  await form.getByLabel("Authenticator code", { exact: true }).fill(app);
  await form.getByRole("button", { name: "Sign in" }).click();
}

test("an admin adds a user, who enrolls a passkey and signs in with it, then with a recovery code", async ({ browser }) => {
  // The first admin is added on the daemon's machine.
  const added = cli(["user", "add", "root", "--display-name", "Root Admin", "--scope", "admin"]);
  const rootLink = added.split("\n").find((l) => l.includes("#/enroll/"))!.trim();
  const admin = await device(browser);
  await enroll(admin.page, rootLink, "Admin laptop");
  expect(await admin.credentials()).toBe(1);

  // The admin adds Ana on the Users page.
  await admin.page.getByRole("link", { name: "Users" }).click();
  const add = admin.page.getByRole("form", { name: "Add a user" });
  await add.getByLabel("Name", { exact: true }).fill("ana");
  await add.getByLabel("Display name").fill("Ana Lima");
  await add.getByLabel("Scope").selectOption("write");
  await add.getByRole("button", { name: "Add user" }).click();
  const anaLink = (await admin.page.locator("code.secret").filter({ hasText: "#/enroll/" }).innerText()).trim();

  // Ana enrolls on her own device.
  const ana = await device(browser);
  const { app, codes } = await enroll(ana.page, anaLink, "Ana's phone");
  expect(codes).toHaveLength(10);
  expect(await ana.credentials()).toBe(1);

  // She signs in with the passkey: no user name typed.
  await signOut(ana.page);
  await ana.page.getByRole("button", { name: "Sign in with a passkey" }).click();
  await expect(ana.page.getByRole("navigation", { name: "Main" })).toBeVisible();
  await ana.page.getByRole("link", { name: "Account" }).click();
  await expect(ana.page.locator("main")).toContainText("ana");
  await expect(ana.page.locator("main")).toContainText("Ana's phone");

  // Then with a recovery code plus her authenticator code.
  await signOut(ana.page);
  await fallback(ana.page, "ana", codes[0], await app.next());
  const saved = ana.page.getByRole("button", { name: "I saved them" });
  const nav = ana.page.getByRole("navigation", { name: "Main" });
  await expect(saved.or(nav)).toBeVisible();
  if (await saved.isVisible()) await saved.click();
  await expect(nav).toBeVisible();
  // The recovery code is spent.
  await signOut(ana.page);
  await fallback(ana.page, "ana", codes[0], await app.next());
  await expect(ana.page.getByRole("alert")).toContainText("sign-in failed");

  // The admin sees both accounts active.
  const list = cli(["user", "list"]);
  expect(list).toMatch(/root\s+admin\s+active/);
  expect(list).toMatch(/ana\s+write\s+active/);

  await admin.context.close();
  await ana.context.close();
});

test("an API token opens no session, and repeated failures lock the account", async ({ browser }) => {
  const added = cli(["user", "add", "bea", "--scope", "read"]);
  const link = added.split("\n").find((l) => l.includes("#/enroll/"))!.trim();
  const bea = await device(browser);
  const { app, codes } = await enroll(bea.page, link, "Laptop");
  await signOut(bea.page);

  // A token pasted on the sign-in page is refused, and the token login
  // route refuses it too.
  const token = cli(["token", "create", "--name", "pasted", "--scope", "admin"]).trim();
  await fallback(bea.page, "bea", token, await app.next());
  await expect(bea.page.getByRole("alert")).toContainText("sign-in failed");
  await expect(bea.page.getByRole("navigation", { name: "Main" })).toHaveCount(0);
  const res = await bea.page.request.post(base + "/api/v1/ui/login", { headers: { "X-Icaro-CSRF": "1" }, data: { token } });
  expect(res.status()).toBe(403);
  expect(await res.text()).toContain("this daemon signs in user accounts");

  // A sign-in that works resets the count.
  await fallback(bea.page, "bea", codes[0], await app.next());
  const saved = bea.page.getByRole("button", { name: "I saved them" });
  const nav = bea.page.getByRole("navigation", { name: "Main" });
  await expect(saved.or(nav)).toBeVisible();
  if (await saved.isVisible()) await saved.click();
  await expect(nav).toBeVisible();
  await signOut(bea.page);

  // Six wrong codes: the first five fail, and lock the account, so the
  // sixth is refused even with a good recovery code and authenticator
  // code. Every refusal reads the same.
  for (let i = 0; i < 5; i++) {
    await fallback(bea.page, "bea", "icu_wrong-code-" + i, "000000");
    await expect(bea.page.getByRole("alert")).toContainText("sign-in failed");
  }
  await fallback(bea.page, "bea", codes[1], await app.next());
  await expect(bea.page.getByRole("alert")).toContainText("sign-in failed");
  await expect(bea.page.getByRole("navigation", { name: "Main" })).toHaveCount(0);
  // The passkey is refused too while the account is locked.
  await bea.page.getByRole("button", { name: "Sign in with a passkey" }).click();
  await expect(bea.page.getByRole("alert")).toContainText("sign-in failed");
  expect(cli(["user", "list"])).toMatch(/bea\s+read\s+active \(locked until/);

  await bea.context.close();
});
