import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { expect, test, type Page } from "@playwright/test";

// Phase 4 acceptance: create, run and cancel a workflow from the UI.

// Tests sign in by pasting an API token; the one-time `icaro ui` link is
// covered by its own test (it is single use).
async function login(page: Page) {
  await page.goto("/ui/");
  await page.getByLabel("API token").fill(process.env.ICARO_E2E_TOKEN!);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("navigation", { name: "Main" })).toBeVisible();
}

// apiCall uses the browser's cookie session, as the UI does.
async function apiCall(page: Page, method: string, path: string, body?: string) {
  return page.evaluate(
    async ([m, p, b]) => {
      const res = await fetch(p!, { method: m!, headers: { "X-Icaro-CSRF": "1", "Content-Type": "application/yaml" }, body: b ?? undefined });
      return { status: res.status, body: await res.text() };
    },
    [method, path, body ?? null],
  );
}

test("the one-time sign-in link works once", async ({ page }) => {
  await page.goto(process.env.ICARO_E2E_LOGIN!);
  await expect(page.getByRole("navigation", { name: "Main" })).toBeVisible();
  await page.context().clearCookies();
  await page.goto(process.env.ICARO_E2E_LOGIN!);
  await expect(page.getByRole("alert")).toContainText(/unauthorized/i);
});

test("create a workflow in the form editor, run it, and watch it succeed", async ({ page }) => {
  await login(page);
  await page.getByRole("link", { name: "New workflow" }).click();
  const name = page.getByLabel("Name", { exact: true }).first();
  await name.fill("e2e-hello");
  await expect(page.getByText("valid", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Validate & save" }).click();
  await expect(page.getByRole("heading", { name: /e2e-hello/ })).toBeVisible();

  await page.getByRole("button", { name: "Run", exact: true }).click();
  await expect(page.getByRole("heading", { name: /Run/ })).toBeVisible();
  // Status arrives over SSE, not polling.
  await expect(page.locator("h1 .badge")).toHaveText("succeeded", { timeout: 90_000 });
  await page.getByRole("button", { name: /hello/ }).first().click();
  await expect(page.getByLabel("Logs for hello")).toContainText("hello", { timeout: 15_000 });
  // The selected step is ringed in the graph. React Flow 13's layered
  // selected shadow once lost to the app's own node shadow.
  const node = page.getByRole("figure", { name: "Workflow graph" }).locator(".react-flow__node.selected");
  await expect(node).toHaveCount(1);
  await expect(node).toHaveCSS("box-shadow", /0px 0px 0px 2px/);
});

test("an invalid edit shows inline issues and cannot be saved", async ({ page }) => {
  await login(page);
  await page.getByRole("link", { name: "New workflow" }).click();
  await page.getByLabel("Name", { exact: true }).first().fill("Bad Name");
  await expect(page.getByText(/issue\(s\)/)).toBeVisible();
  await expect(page.getByRole("button", { name: "Validate & save" })).toBeDisabled();
  await page.getByRole("tab", { name: "YAML" }).click();
  await expect(page.getByLabel("Validation issues")).toContainText("/name");
});

test("step cards collapse to one line, flag their issues, and open from the graph", async ({ page }) => {
  await login(page);
  await page.getByRole("link", { name: "New workflow" }).click();
  await page.getByRole("button", { name: "Add step" }).click();
  await expect(page.getByLabel("Id", { exact: true })).toHaveCount(2);

  const hello = page.getByRole("button", { name: /^Step hello/ });
  await hello.click();
  await expect(hello).toHaveAttribute("aria-expanded", "false");
  await expect(hello).toContainText("alpine");
  await expect(page.getByLabel("Id", { exact: true })).toHaveCount(1);

  // An issue inside a collapsed step shows on its header.
  await page.getByLabel("Id", { exact: true }).fill("Bad Id");
  const second = page.getByRole("button", { name: /^Step Bad Id/ });
  await second.click();
  await expect(page.locator(".step-card.collapsed .badge.failed")).toHaveText("1 issue");

  await page.getByRole("button", { name: "Expand all" }).click();
  await expect(page.getByLabel("Id", { exact: true })).toHaveCount(2);
  await page.getByRole("button", { name: "Collapse all" }).click();
  await expect(page.getByLabel("Id", { exact: true })).toHaveCount(0);

  // A click on a graph node opens that step.
  await page.getByRole("figure", { name: "Workflow graph" }).getByLabel("hello", { exact: false }).first().click();
  await expect(hello).toHaveAttribute("aria-expanded", "true");

  // The graph's zoom buttons show their icons. React Flow 13 moved its
  // styles into a cascade layer, and the app's button padding then
  // squeezed each icon to nothing.
  const icons = page.locator(".graph .react-flow__controls-button svg");
  await expect(icons).toHaveCount(3);
  for (const icon of await icons.all()) {
    expect((await icon.boundingBox())?.width ?? 0).toBeGreaterThanOrEqual(10);
  }
});

test("a stored workflow's collapsed steps stay collapsed on the next visit", async ({ page }) => {
  await login(page);
  const yaml = [
    "version: 1",
    "name: e2e-fold",
    "steps:",
    "  - id: one",
    "    image: mirror.gcr.io/library/alpine:3.24",
    "    command: echo one",
    "  - id: two",
    "    image: mirror.gcr.io/library/alpine:3.24",
    "    command: echo two",
    "",
  ].join("\n");
  const created = await apiCall(page, "POST", "/api/v1/workflows", yaml);
  expect([200, 201]).toContain(created.status);
  await page.goto("/ui/#/workflows/e2e-fold/edit");
  await page.getByRole("button", { name: /^Step two/ }).click();
  await expect(page.getByLabel("Id", { exact: true })).toHaveCount(1);

  await page.reload();
  await expect(page.getByRole("button", { name: /^Step two/ })).toHaveAttribute("aria-expanded", "false");
  await expect(page.getByRole("button", { name: /^Step one/ })).toHaveAttribute("aria-expanded", "true");
  // Switching to YAML and back keeps it too.
  await page.getByRole("tab", { name: "YAML" }).click();
  await page.getByRole("tab", { name: "Form" }).click();
  await expect(page.getByRole("button", { name: /^Step two/ })).toHaveAttribute("aria-expanded", "false");
});

test("cancel a running workflow", async ({ page }) => {
  await login(page);
  const yaml = [
    "version: 1",
    "name: e2e-slow",
    "steps:",
    "  - id: wait",
    "    image: mirror.gcr.io/library/alpine:3.24",
    "    command: sleep 300",
    "",
  ].join("\n");
  const created = await apiCall(page, "POST", "/api/v1/workflows", yaml);
  expect([200, 201]).toContain(created.status);
  await page.goto("/ui/#/workflows/e2e-slow");
  await page.getByRole("button", { name: "Run", exact: true }).click();
  await expect(page.locator("h1 .badge")).toHaveText("running", { timeout: 60_000 });
  await page.getByRole("button", { name: "Cancel" }).click();
  await expect(page.locator("h1 .badge")).toHaveText("cancelled", { timeout: 60_000 });
});

test("approve a waiting step from the run page; its comment reaches the next step", async ({ page }) => {
  await login(page);
  const yaml = [
    "version: 1",
    "name: e2e-gated",
    "steps:",
    "  - id: gate",
    "    approval:",
    '      message: "Ship it?"',
    "  - id: after",
    "    needs: [gate]",
    "    image: mirror.gcr.io/library/alpine:3.24",
    "    command: 'echo \"approved by ${{ steps.gate.outputs.approved_by }}: ${{ steps.gate.outputs.comment }}\"'",
    "",
  ].join("\n");
  const created = await apiCall(page, "POST", "/api/v1/workflows", yaml);
  expect([200, 201]).toContain(created.status);
  await page.goto("/ui/#/workflows/e2e-gated");
  await page.getByRole("button", { name: "Run", exact: true }).click();
  await expect(page.locator("h1 .badge")).toHaveText("waiting", { timeout: 60_000 });
  const request = page.getByRole("region", { name: /Waiting for approval/ });
  await expect(request).toContainText("Ship it?");
  // A rejection needs a reason.
  await expect(request.getByRole("button", { name: "Reject" })).toBeDisabled();
  await request.getByLabel("Comment").fill("looks good");
  await request.getByRole("button", { name: "Approve" }).click();
  await expect(page.locator("h1 .badge")).toHaveText("succeeded", { timeout: 90_000 });
  await page.getByRole("button", { name: /after/ }).first().click();
  await expect(page.getByLabel("Logs for after")).toContainText("approved by token:e2e: looks good", { timeout: 15_000 });
});

test("a manifest edit commits to the local pack; an invalid edit is rejected", async ({ page }) => {
  await login(page);
  await page.goto("/ui/#/integrations/webhook");
  await expect(page.getByRole("heading", { name: /webhook/ })).toBeVisible();
  const editor = page.locator(".cm-content");
  await expect(editor).toContainText("name: webhook");
  // Saving the builtin copies it into the local pack as a commit.
  await page.getByRole("button", { name: "Validate & commit" }).click();
  await expect(page.getByRole("status").filter({ hasText: /Committed [0-9a-f]{8} to the local pack/ })).toBeVisible();
  // Break the manifest: the daemon rejects it before writing anything.
  await editor.click();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type("version: 1\nname: webhook\nbogus_field: true\n");
  await page.getByRole("button", { name: "Validate & commit" }).click();
  await expect(page.getByLabel("Validation issues").first()).toContainText("bogus_field");
});

test("the usage page shows transcript usage with its source and an estimated cost", async ({ page }) => {
  // A Claude Code transcript in a profile home, as an agent session writes it.
  const dir = join(process.env.ICARO_E2E_HOME!, "home", "e2e", ".claude", "projects", "-workspace");
  mkdirSync(dir, { recursive: true });
  const line = (id: string, model: string) =>
    JSON.stringify({
      type: "assistant",
      timestamp: new Date().toISOString(),
      requestId: `req_${id}`,
      message: { id: `msg_${id}`, model, usage: { input_tokens: 1200, output_tokens: 300 } },
    });
  writeFileSync(join(dir, "session.jsonl"), [line("1", "claude-sonnet-4-20250514"), line("2", "claude-future-9")].join("\n") + "\n");

  await login(page);
  await page.getByRole("link", { name: "Usage" }).click();
  await expect(page.getByRole("heading", { name: "Usage", level: 1 })).toBeVisible();
  const detail = page.getByRole("table", { name: "Usage by source and model" });
  const priced = detail.getByRole("row").filter({ hasText: "claude-sonnet-4-20250514" });
  await expect(priced).toContainText("profile:e2e");
  await expect(priced).toContainText("1,200");
  await expect(priced).toContainText("~$");
  await expect(priced).toContainText("high");
  // An unpriced model never gets a guessed cost.
  await expect(detail.getByRole("row").filter({ hasText: "claude-future-9" })).toContainText("n/a");
  await expect(page.getByRole("table", { name: "Usage by day" }).getByRole("row").nth(1)).toContainText("≥ ~$");
});

// Phase 17 acceptance: a caller runs a callee as a child run, reads its
// output, and the run page links the two.
test("a call step links the caller's run and the child run", async ({ page }) => {
  await login(page);
  const callee = [
    "version: 1",
    "name: e2e-callee",
    "triggers: [{type: call}]",
    "outputs:",
    "  line: ${{ steps.say.outputs.line }}",
    "steps:",
    "  - id: say",
    "    image: mirror.gcr.io/library/alpine:3.24",
    "    command: echo from-callee",
    "    outputs: {line: stdout}",
    "",
  ].join("\n");
  const caller = [
    "version: 1",
    "name: e2e-caller",
    "steps:",
    "  - id: sub",
    "    call: {workflow: e2e-callee}",
    "  - id: after",
    "    needs: [sub]",
    "    image: mirror.gcr.io/library/alpine:3.24",
    '    command: echo "got ${{ steps.sub.outputs.line }}"',
    "",
  ].join("\n");
  for (const y of [callee, caller]) {
    const r = await apiCall(page, "POST", "/api/v1/workflows", y);
    expect([200, 201]).toContain(r.status);
  }
  await page.goto("/ui/#/workflows/e2e-callee");
  await expect(page.getByLabel("Calls")).toContainText("e2e-caller");
  await page.goto("/ui/#/workflows/e2e-caller");
  await page.getByRole("button", { name: "Run", exact: true }).click();
  await expect(page.locator("h1 .badge")).toHaveText("succeeded", { timeout: 90_000 });
  await page.getByRole("button", { name: /after/ }).first().click();
  await expect(page.getByLabel("Logs for after")).toContainText("got from-callee", { timeout: 15_000 });
  await page.getByRole("button", { name: /sub/ }).first().click();
  await page.getByLabel("Call step").getByRole("link", { name: /.+/ }).last().click();
  await expect(page.getByText("Called by")).toBeVisible();
  await expect(page.getByRole("link", { name: "e2e-callee" })).toBeVisible();
});

test("the form editor adds a commit check with the reporter's target prefilled from the trigger", async ({ page }) => {
  await login(page);
  await page.getByRole("link", { name: "New workflow" }).click();
  await page.getByLabel("Name", { exact: true }).first().fill("e2e-checks");
  await page.getByRole("button", { name: "Add trigger" }).click();
  await page.getByLabel("Trigger 1 kind").selectOption("int:github");
  await page.getByLabel("Event", { exact: true }).selectOption("pull_request.opened");
  await page.getByRole("button", { name: "Add check" }).click();
  await expect(page.getByLabel("Check 1 integration")).toHaveValue("github");
  await expect(page.getByLabel("Target sha")).toHaveValue("${{ trigger.head_sha }}");
  await expect(page.getByLabel("Target repo")).toHaveValue("${{ trigger.repo }}");
  // GitHub's default reporter is check runs: annotations and rerun.
  await expect(page.getByLabel("Annotations", { exact: true })).toBeVisible();
  await page.getByLabel(/Re-run on the provider/).check();
  await page.getByRole("tab", { name: "YAML" }).click();
  await expect(page.locator(".cm-content")).toContainText("rerun: true");
  await expect(page.getByText("valid", { exact: true })).toBeVisible();
});
