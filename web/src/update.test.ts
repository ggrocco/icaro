import { afterEach, describe, expect, it, vi } from "vitest";
import {
  banner,
  installAction,
  loadDismissed,
  outcomeText,
  policyText,
  saveDismissed,
  subscribeUpdate,
  updateApi,
  waitingText,
  type UpdateStatus,
} from "./update";

const status = (over: Partial<UpdateStatus> = {}): UpdateStatus => ({
  current: "v1.0.0",
  available: false,
  policy: { auto: "notify", channel: "stable", checks: true },
  install: { mode: "self" },
  ...over,
});

describe("banner", () => {
  const none = new Set<string>();

  it("shows nothing before the first status or when up to date", () => {
    expect(banner(undefined, undefined, none)).toBeUndefined();
    expect(banner(status(), "v1.0.0", none)).toBeUndefined();
  });

  it("offers a newer release with Install now", () => {
    const s = status({ available: true, latest: "v1.1.0", notes_url: "https://x/notes" });
    expect(banner(s, "v1.0.0", none)).toEqual({
      kind: "available",
      version: "v1.1.0",
      current: "v1.0.0",
      notes: "https://x/notes",
      action: { type: "install" },
    });
  });

  it("needs a known newer version and the page's own version", () => {
    expect(banner(status({ available: false, latest: "v1.1.0" }), "v1.0.0", none)).toBeUndefined();
    expect(banner(status({ available: true }), "v1.0.0", none)).toBeUndefined();
    expect(banner(status({ current: "v1.1.0" }), undefined, none)).toBeUndefined();
    expect(banner(status({ current: "" }), "v1.0.0", none)).toBeUndefined();
    const li = { version: "v2", outcome: "rolled_back" as const };
    expect(banner(status({ last_install: li }), "v1.0.0", none)).toMatchObject({ key: "v2@" });
  });

  it("hides a skipped version", () => {
    expect(banner(status({ available: true, latest: "v1.1.0", skipped: "v1.1.0" }), "v1.0.0", none)).toBeUndefined();
    expect(banner(status({ available: true, latest: "v1.2.0", skipped: "v1.1.0" }), "v1.0.0", none)?.kind).toBe("available");
  });

  it("shows a staged install before the offer", () => {
    const s = status({ available: true, latest: "v1.1.0", pending: "v1.1.0", waiting: "the update window" });
    expect(banner(s, "v1.0.0", none)).toEqual({ kind: "pending", version: "v1.1.0", waiting: "the update window" });
  });

  it("tells a page from the old version to reload", () => {
    expect(banner(status({ current: "v1.1.0" }), "v1.0.0", none)).toEqual({ kind: "updated", version: "v1.1.0" });
  });

  it("shows a rollback until it is dismissed", () => {
    const li = { version: "v1.1.0", from: "v1.0.0", outcome: "rolled_back" as const, error: "health timed out", at: "2026-12-16T10:00:00Z" };
    const s = status({ last_install: li, available: true, latest: "v1.1.0", failed: "v1.1.0" });
    const b = banner(s, "v1.0.0", none);
    expect(b).toEqual({ kind: "rolled_back", key: "v1.1.0@2026-12-16T10:00:00Z", version: "v1.1.0", from: "v1.0.0", error: "health timed out" });
    expect(banner(s, "v1.0.0", new Set([b?.kind === "rolled_back" ? b.key : ""]))?.kind).toBe("available");
    expect(banner(status({ last_install: { ...li, outcome: "installed" } }), "v1.0.0", none)).toBeUndefined();
  });
});

describe("installAction", () => {
  it("names the package manager's command or the reason", () => {
    expect(installAction(status({ install: { mode: "package_manager", command: "brew upgrade icaro" } }))).toEqual({
      type: "command",
      command: "brew upgrade icaro",
    });
    expect(installAction(status({ install: { mode: "unsupported", reason: "the binary is not writable" } }))).toEqual({
      type: "manual",
      reason: "the binary is not writable",
    });
    expect(installAction(status({ install: { mode: "unsupported" } }))).toEqual({
      type: "manual",
      reason: "this install cannot replace its own binary",
    });
    expect(installAction(status({ install: { mode: "unsupported", command: "x", reason: "r" } }))).toEqual({ type: "manual", reason: "r" });
    expect(installAction(status({ install: { mode: "package_manager", reason: "no command known" } }))).toEqual({
      type: "manual",
      reason: "no command known",
    });
    expect(installAction(status({ manual: true }))).toEqual({
      type: "manual",
      reason: "this release must be installed by hand; read its release notes first",
    });
  });
});

describe("texts", () => {
  it("describes the wait and the last install", () => {
    expect(policyText).toEqual({
      off: "Off: no notices, nothing installed",
      notify: "Notify: show new releases, install only when asked",
      install: "Install: install new releases at a quiet moment",
    });
    expect(waitingText(undefined)).toBe("waiting for a quiet moment");
    expect(waitingText("the update window")).toBe("waiting for the update window");
    expect(outcomeText({ version: "v2", from: "v1", outcome: "installed" })).toBe("Installed v2 from v1");
    expect(outcomeText({ version: "v2", outcome: "installed" })).toBe("Installed v2");
    expect(outcomeText({ version: "v2", from: "v1", outcome: "rolled_back", error: "boom" })).toBe("v2 did not start and was rolled back to v1: boom");
    expect(outcomeText({ version: "v2", outcome: "rolled_back" })).toBe("v2 did not start and was rolled back");
    expect(outcomeText({ version: "v2", outcome: "failed", error: "disk full" })).toBe("Installing v2 failed: disk full");
    expect(outcomeText({ version: "v2", outcome: "failed" })).toBe("Installing v2 failed");
  });
});

describe("dismissed rollbacks", () => {
  it("round-trips through storage and survives junk or a missing store", () => {
    const m = new Map<string, string>();
    const store = { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v) };
    saveDismissed(new Set(["a", "b"]), store);
    expect([...loadDismissed(store)]).toEqual(["a", "b"]);
    m.set("icaro.update.dismissed", "{not json");
    expect(loadDismissed(store).size).toBe(0);
    m.set("icaro.update.dismissed", JSON.stringify(["x", 3]));
    expect([...loadDismissed(store)]).toEqual(["x"]);
    expect(loadDismissed(undefined).size).toBe(0);
    saveDismissed(new Set(Array.from({ length: 12 }, (_, i) => `k${i}`)), store);
    expect(loadDismissed(store).size).toBe(10);
    const throwing = {
      getItem: () => null,
      setItem: () => {
        throw new Error("full");
      },
    };
    expect(() => saveDismissed(new Set(["a"]), throwing)).not.toThrow();
  });
});

describe("update api", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("calls the daemon's routes with the CSRF header on writes", async () => {
    const calls: [string, string, string | undefined][] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (path: string, init: RequestInit) => {
        calls.push([init.method ?? "", path, init.body as string | undefined]);
        return new Response(JSON.stringify(status()), { status: 200 });
      }),
    );
    await updateApi.status();
    await updateApi.check();
    await updateApi.install();
    await updateApi.skip("v1.1.0");
    expect(calls).toEqual([
      ["GET", "/api/v1/update", undefined],
      ["POST", "/api/v1/update/check", undefined],
      ["POST", "/api/v1/update/install", undefined],
      ["POST", "/api/v1/update/skip", '{"version":"v1.1.0"}'],
    ]);
  });

  it("follows the event stream, skips a broken event, and reopens a stream the browser gave up on", () => {
    vi.useFakeTimers();
    const sources: Src[] = [];
    class Src {
      static CLOSED = 2;
      listeners: Record<string, (m: Event) => void> = {};
      onerror: (() => void) | null = null;
      readyState = 1;
      closed = false;
      constructor(
        public url: string,
        public init: EventSourceInit,
      ) {
        sources.push(this);
      }
      addEventListener(name: string, f: (m: Event) => void) {
        this.listeners[name] = f;
      }
      close() {
        this.closed = true;
        this.readyState = 2;
      }
    }
    vi.stubGlobal("EventSource", Src);
    const got: UpdateStatus[] = [];
    const stop = subscribeUpdate((s) => got.push(s), 100);
    const src = sources[0];
    expect(src.url).toBe("/api/v1/update/events");
    expect(src.init).toEqual({ withCredentials: true });
    src.listeners.update({ data: JSON.stringify(status({ latest: "v2" })) } as MessageEvent);
    src.listeners.update({ data: "{broken" } as MessageEvent);
    expect(got.map((s) => s.latest)).toEqual(["v2"]);
    // A dropped connection the browser retries by itself.
    src.readyState = 0;
    src.onerror?.();
    vi.advanceTimersByTime(100);
    expect(sources).toHaveLength(1);
    // An error answer closes it: it is opened again after the delay.
    src.readyState = 2;
    src.onerror?.();
    vi.advanceTimersByTime(99);
    expect(sources).toHaveLength(1);
    vi.advanceTimersByTime(1);
    expect(sources).toHaveLength(2);
    // After stop, nothing is reopened.
    sources[1].readyState = 2;
    sources[1].onerror?.();
    stop();
    vi.advanceTimersByTime(1000);
    expect(sources).toHaveLength(2);
    expect(sources[1].closed).toBe(true);
    vi.useRealTimers();
  });

  it("stops a pending reopen", () => {
    vi.useFakeTimers();
    const made: { readyState: number; onerror: (() => void) | null }[] = [];
    vi.stubGlobal(
      "EventSource",
      class {
        static CLOSED = 2;
        readyState = 2;
        onerror: (() => void) | null = null;
        constructor() {
          made.push(this);
        }
        addEventListener() {}
        close() {}
      },
    );
    const stop = subscribeUpdate(() => {});
    made[0].onerror?.();
    stop();
    vi.advanceTimersByTime(5000);
    expect(made).toHaveLength(1);
    vi.useRealTimers();
  });
});
