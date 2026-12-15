import { describe, expect, it } from "vitest";
import type { GitHubAppFlow, GitHubAppStatus, IntegrationInfo } from "./api";
import { appMode, hasGitHubApp, installationState, waitFlow, webLink } from "./githubapp";

const info = (auth?: string[]): IntegrationInfo => ({ name: "github", pack: "builtin", hosts: [], events: [], actions: [], auth });
const flow = (status: string, extra: Partial<GitHubAppFlow> = {}): GitHubAppFlow => ({
  id: "f1",
  integration: "github",
  start_url: "",
  expires_at: "",
  status,
  webhook_active: false,
  ...extra,
});
const st = (extra: Partial<GitHubAppStatus>): GitHubAppStatus => ({ integration: "github", mode: "none", host: "api.github.com", installations: [], web_base: "", ...extra });
const now = () => Promise.resolve();

describe("githubapp", () => {
  it("finds github-app auth", () => {
    expect(hasGitHubApp(info(["app: github-app (credentials github.app_id, github.app_private_key)", "token: bearer"]))).toBe(true);
    expect(hasGitHubApp(info(["token: bearer (credential gitlab.token)"]))).toBe(false);
    expect(hasGitHubApp(info())).toBe(false);
  });
  it("labels installations", () => {
    const i = { id: 1, account: "a", suspended: false, removed: false };
    expect(installationState(i)).toBe("active");
    expect(installationState({ ...i, suspended: true })).toBe("suspended");
    expect(installationState({ ...i, suspended: true, removed: true })).toBe("removed");
  });
  it("describes the mode", () => {
    expect(appMode(st({ mode: "app", app_id: "42", app: { app_id: "42", slug: "icaro-x" } }))).toBe("GitHub App icaro-x on api.github.com");
    expect(appMode(st({ mode: "app", app_id: "42" }))).toBe("GitHub App 42 on api.github.com");
    expect(appMode(st({ mode: "token" }))).toBe("Token (github.token) on api.github.com; no GitHub App");
    expect(appMode(st({}))).toBe("No credentials on api.github.com");
  });
  it("keeps only web links", () => {
    expect(webLink("https://github.com/apps/x")).toBe("https://github.com/apps/x");
    expect(webLink("http://ghe.local/apps/x")).toBe("http://ghe.local/apps/x");
    expect(webLink("javascript:alert(1)")).toBeUndefined();
    expect(webLink("not a url")).toBeUndefined();
    expect(webLink(undefined)).toBeUndefined();
  });
});

describe("waitFlow", () => {
  it("returns the finished flow", async () => {
    const answers = [flow("pending"), flow("done", { app: { app_id: "42" } })];
    const f = await waitFlow("f1", () => Promise.resolve(answers.shift()!), now, () => false);
    expect(f?.app?.app_id).toBe("42");
  });
  it("reports a failed flow", async () => {
    await expect(waitFlow("f1", () => Promise.resolve(flow("failed", { error: "bad code" })), now, () => false)).rejects.toThrow("bad code");
    await expect(waitFlow("f1", () => Promise.resolve(flow("failed")), now, () => false)).rejects.toThrow("unknown error");
  });
  it("reports an expired flow", async () => {
    await expect(waitFlow("f1", () => Promise.reject(Object.assign(new Error("not found"), { status: 404 })), now, () => false)).rejects.toThrow("expired");
    await expect(waitFlow("f1", () => Promise.reject(new Error("boom")), now, () => false)).rejects.toThrow("boom");
  });
  it("stops when asked", async () => {
    expect(await waitFlow("f1", () => Promise.resolve(flow("pending")), now, () => true)).toBeUndefined();
    // Stopped while it slept: it does not fetch again.
    let n = 0;
    let fetched = 0;
    const get = () => {
      fetched++;
      return Promise.resolve(flow("pending"));
    };
    expect(await waitFlow("f1", get, now, () => n++ > 0)).toBeUndefined();
    expect(fetched).toBe(0);
  });
});
