import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, CSRF_HEADER } from "./api";
import {
  author,
  botLabel,
  botsApi,
  canCancel,
  canRetry,
  deliveryNote,
  deliveryPending,
  displayActor,
  firstLine,
  handoffOf,
  logTarget,
  parseOrigin,
  tabThread,
  takeoverOpen,
  threadLabel,
  threadPending,
  toolLabel,
  type BotThreadDetail,
} from "./bots";
import type { Takeover } from "./api";

interface Call {
  method: string;
  path: string;
  body?: unknown;
  csrf?: string;
}

// stub answers every request with body(path) and records it.
function stub(body: (path: string, method: string) => unknown, status = 200) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (path: string, init: RequestInit) => {
      const headers = (init.headers ?? {}) as Record<string, string>;
      calls.push({ method: init.method ?? "GET", path, body: init.body ? JSON.parse(String(init.body)) : undefined, csrf: headers[CSRF_HEADER] });
      const b = body(path, init.method ?? "GET");
      if (b === undefined) return new Response(null, { status: 204 });
      return new Response(JSON.stringify(b), { status });
    }),
  );
  return calls;
}

describe("bots api", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("lists bots with the profiles they may run under, null as empty", async () => {
    const calls = stub((p) => (p.includes("all") ? { bots: [{ name: "old" }], profiles: ["claude"] } : { bots: null, profiles: null }));
    expect(await botsApi.list()).toEqual({ bots: [], profiles: [], computerProfiles: [] });
    expect(await botsApi.list(true)).toEqual({ bots: [{ name: "old" }], profiles: ["claude"], computerProfiles: [] });
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual(["GET /api/v1/bots", "GET /api/v1/bots?all=true"]);
  });

  it("manages a bot with the CSRF header on every change", async () => {
    const calls = stub((_p, m) => (m === "DELETE" ? undefined : m === "POST" && _p.endsWith("reset-login") ? { changed: null } : { name: "billing bot" }));
    await botsApi.get("billing bot");
    await botsApi.create({ name: "billing", profile: "claude" });
    await botsApi.update("billing bot", { instructions: "Be brief." });
    await botsApi.move("billing bot", "pause");
    expect(await botsApi.resetLogin("billing bot")).toEqual([]);
    expect(await botsApi.remove("billing bot")).toBeUndefined();
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual([
      "GET /api/v1/bots/billing%20bot",
      "POST /api/v1/bots",
      "PATCH /api/v1/bots/billing%20bot",
      "POST /api/v1/bots/billing%20bot/pause",
      "POST /api/v1/bots/billing%20bot/reset-login",
      "DELETE /api/v1/bots/billing%20bot",
    ]);
    expect(calls[0].csrf).toBeUndefined();
    expect(calls.slice(1).every((c) => c.csrf === "1")).toBe(true);
    expect(calls[1].body).toEqual({ name: "billing", profile: "claude" });
    expect(calls[2].body).toEqual({ instructions: "Be brief." });
  });

  it("sends to a thread, leaving out an empty thread and title", async () => {
    const calls = stub(() => ({ thread: { id: "t1" }, message: {}, delivery: {} }));
    await botsApi.send("billing", "hi");
    await botsApi.send("billing", "look into it", "new", "Invoices");
    expect(calls.map((c) => c.body)).toEqual([{ text: "hi" }, { text: "look into it", thread: "new", title: "Invoices" }]);
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual(["POST /api/v1/bots/billing/messages", "POST /api/v1/bots/billing/messages"]);
  });

  it("reads threads, a thread with its messages, and closes one", async () => {
    const calls = stub((p, m) =>
      m === "POST" ? { id: "t/1", status: "closed" } : p.includes("/threads/") ? { id: "t/1", messages: null } : { threads: null },
    );
    expect(await botsApi.threads("billing")).toEqual([]);
    await botsApi.threads("billing", true);
    expect((await botsApi.thread("billing", "t/1")).messages).toEqual([]);
    expect((await botsApi.closeThread("billing", "t/1")).status).toBe("closed");
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual([
      "GET /api/v1/bots/billing/threads",
      "GET /api/v1/bots/billing/threads?all=true",
      "GET /api/v1/bots/billing/threads/t%2F1",
      "POST /api/v1/bots/billing/threads/t%2F1/close",
    ]);
  });

  it("lists, cancels and retries deliveries, one bot's and every bot's", async () => {
    const calls = stub((p, m) =>
      m === "POST" ? { id: "d1" } : p.includes("bot-deliveries?") ? { deliveries: [{ id: "d1", bot: "billing" }] } : { deliveries: null },
    );
    expect(await botsApi.deliveries("billing")).toEqual([]);
    await botsApi.deliveries("billing", { thread: "main", status: ["queued", "running"], limit: 20 });
    expect(await botsApi.allDeliveries({ origin: ["person"], status: ["failed", "interrupted"], limit: 10, thread: "ignored" })).toEqual([
      { id: "d1", bot: "billing" },
    ]);
    expect(await botsApi.allDeliveries()).toEqual([]);
    await botsApi.allDeliveries({ origin: ["bot", "workflow"] });
    await botsApi.cancel("billing", "d 1");
    await botsApi.retry("billing", "d 1");
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual([
      "GET /api/v1/bots/billing/deliveries",
      "GET /api/v1/bots/billing/deliveries?thread=main&status=queued%2Crunning&limit=20",
      "GET /api/v1/bot-deliveries?status=failed%2Cinterrupted&origin=person&limit=10",
      "GET /api/v1/bot-deliveries",
      "GET /api/v1/bot-deliveries?origin=bot%2Cworkflow",
      "POST /api/v1/bots/billing/deliveries/d%201/cancel",
      "POST /api/v1/bots/billing/deliveries/d%201/retry",
    ]);
  });

  it("lists the computer profiles a bot may name", async () => {
    stub(() => ({ bots: [], profiles: ["claude"], computer_profiles: ["web"] }));
    expect((await botsApi.list()).computerProfiles).toEqual(["web"]);
  });

  it("drives a bot's computer, its panel and its takeover", async () => {
    const calls = stub((p, m) => {
      if (m === "POST" && p.endsWith("/stop")) return undefined;
      if (m === "POST" && p.endsWith("/reset")) return undefined;
      if (p.endsWith("/computer/tabs")) return { tabs: null };
      if (p.includes("/computer/log")) return p.includes("limit") ? { lines: [{ tool: "browser_open", outcome: "ok" }] } : { lines: null };
      if (p.endsWith("/computer/takeover") && m === "GET") return p.includes("idle") ? { takeover: null } : { takeover: { status: "requested" } };
      if (p.includes("/takeover")) return { status: m === "POST" && p.endsWith("/takeover") ? "active" : "ended" };
      return { status: "stopped", profile: "web" };
    });
    expect((await botsApi.computer("scout bot")).status).toBe("stopped");
    await botsApi.stopComputer("scout bot");
    await botsApi.resetComputer("scout bot");
    expect(await botsApi.tabs("scout bot")).toEqual([]);
    expect(await botsApi.browserLog("scout bot")).toEqual([]);
    expect(await botsApi.browserLog("scout bot", { limit: 20, thread: "th 1" })).toEqual([{ tool: "browser_open", outcome: "ok" }]);
    expect(await botsApi.takeover("scout bot")).toEqual({ status: "requested" });
    expect(await botsApi.takeover("idle")).toBeUndefined();
    expect((await botsApi.takeControl("scout bot", "v_1")).status).toBe("active");
    expect((await botsApi.handBack("scout bot")).status).toBe("ended");
    expect((await botsApi.cancelTakeover("scout bot")).status).toBe("ended");
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual([
      "GET /api/v1/bots/scout%20bot/computer",
      "POST /api/v1/bots/scout%20bot/computer/stop",
      "POST /api/v1/bots/scout%20bot/computer/reset",
      "GET /api/v1/bots/scout%20bot/computer/tabs",
      "GET /api/v1/bots/scout%20bot/computer/log",
      "GET /api/v1/bots/scout%20bot/computer/log?limit=20&thread=th+1",
      "GET /api/v1/bots/scout%20bot/computer/takeover",
      "GET /api/v1/bots/idle/computer/takeover",
      "POST /api/v1/bots/scout%20bot/computer/takeover",
      "POST /api/v1/bots/scout%20bot/computer/takeover/return",
      "POST /api/v1/bots/scout%20bot/computer/takeover/cancel",
    ]);
    expect(calls[8].body).toEqual({ viewer: "v_1" });
    expect(calls.filter((c) => c.method === "POST").every((c) => c.csrf === "1")).toBe(true);
  });

  it("raises the daemon's error", async () => {
    stub(() => ({ error: "bots cannot run on this daemon" }), 503);
    const err = await botsApi.allDeliveries().catch((e) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(503);
    expect(err.message).toBe("bots cannot run on this daemon");
  });
});

describe("delivery rules", () => {
  it("polls while a delivery is on its way", () => {
    for (const s of ["queued", "starting", "running", "waiting"]) expect(deliveryPending(s)).toBe(true);
    for (const s of ["completed", "failed", "interrupted", "cancelled", "", undefined]) expect(deliveryPending(s)).toBe(false);
  });

  it("cancels only what has not ended and is not waiting on another bot", () => {
    expect(["queued", "starting", "running"].every(canCancel)).toBe(true);
    expect(["waiting", "completed", "failed", "interrupted", "cancelled"].some(canCancel)).toBe(false);
  });

  it("retries only what failed, was interrupted or cancelled", () => {
    expect(["failed", "interrupted", "cancelled"].every(canRetry)).toBe(true);
    expect(["queued", "starting", "running", "waiting", "completed"].some(canRetry)).toBe(false);
  });

  it("knows a thread is pending from any of its messages", () => {
    const t = (statuses: (string | undefined)[]): BotThreadDetail => ({
      id: "t",
      bot_id: "b",
      kind: "main",
      status: "open",
      created_at: "",
      last_activity_at: "",
      messages: statuses.map((s, i) => ({
        id: String(i),
        thread_id: "t",
        role: "in",
        body: "",
        origin: "person",
        created_at: "",
        delivery: s ? ({ status: s } as never) : undefined,
      })),
    });
    expect(threadPending(undefined)).toBe(false);
    expect(threadPending(t([]))).toBe(false);
    expect(threadPending(t(["completed", undefined]))).toBe(false);
    expect(threadPending(t(["completed", "running"]))).toBe(true);
  });
});

describe("computer rules", () => {
  const t = (status: Takeover["status"], delivery?: string): Takeover => ({ status, delivery, created_at: "" });

  it("knows an open takeover and the delivery that asked for it", () => {
    expect(takeoverOpen(undefined)).toBe(false);
    expect(takeoverOpen(t("requested"))).toBe(true);
    expect(takeoverOpen(t("active"))).toBe(true);
    expect(takeoverOpen(t("ended"))).toBe(false);
    expect(handoffOf(t("requested", "d1"), "d1")).toEqual(t("requested", "d1"));
    expect(handoffOf(t("active", "d1"), "d1")?.status).toBe("active");
    expect(handoffOf(t("requested", "d1"), "d2")).toBeUndefined();
    expect(handoffOf(t("ended", "d1"), "d1")).toBeUndefined();
    expect(handoffOf(t("active"), "")).toBeUndefined();
    expect(handoffOf(undefined, "d1")).toBeUndefined();
  });

  it("explains a delivery parked by a handoff", () => {
    expect(deliveryNote({ status: "waiting", error: "handoff" })).toBe("waiting for a person to take over the browser");
    expect(deliveryNote({ status: "failed", error: "handoff" })).toBe("handoff");
    expect(deliveryNote({ status: "failed", error: "boom" })).toBe("boom");
    expect(deliveryNote({ status: "waiting", error: "approval" })).toBe("approval");
    expect(deliveryNote({ status: "queued" })).toBeUndefined();
  });

  it("finds the thread that drives a tab", () => {
    const tabs = [
      { tab: "t1", thread: "th_a", state: "open" as const, created_at: "", updated_at: "" },
      { tab: "t2", state: "closed" as const, created_at: "", updated_at: "" },
    ];
    expect(tabThread(tabs, "t1")).toBe("th_a");
    expect(tabThread(tabs, "t2")).toBeUndefined();
    expect(tabThread(tabs, "t9")).toBeUndefined();
    expect(tabThread(tabs, undefined)).toBeUndefined();
    expect(tabThread(undefined, "t1")).toBeUndefined();
  });

  it("labels browser log lines", () => {
    expect(toolLabel({ tool: "browser_click" })).toBe("click");
    expect(toolLabel({ tool: "browser_type", step: 3 })).toBe("type (step 3)");
    expect(toolLabel({ tool: "sign_in", step: 0 })).toBe("sign_in");
    expect(toolLabel({ tool: "vault_browser_fill" })).toBe("vault_browser_fill"); // only a leading browser_ goes
    expect(logTarget({ target: "textbox Search", text: 'red "socks"' })).toBe('textbox Search "red \\"socks\\""');
    expect(logTarget({ target: "button Buy" })).toBe("button Buy");
    expect(logTarget({ text: "x" })).toBe('"x"');
    expect(logTarget({ target: "link", text: "" })).toBe("link");
    expect(logTarget({})).toBe("");
  });
});

describe("labels", () => {
  it("names bots and threads", () => {
    expect(botLabel({ name: "billing", display_name: "Billing" })).toBe("Billing");
    expect(botLabel({ name: "billing" })).toBe("billing");
    expect(threadLabel({ kind: "main", title: "ignored" })).toBe("Main thread");
    expect(threadLabel({ kind: "task", title: "Invoices" })).toBe("Invoices");
    expect(threadLabel({ kind: "task", key: "pr-12" })).toBe("Thread pr-12");
    expect(threadLabel({ kind: "task" })).toBe("Untitled thread");
  });

  it("splits an origin and trusts only a person's", () => {
    expect(parseOrigin("person")).toEqual({ kind: "person", ref: "", trusted: true });
    expect(parseOrigin("bot:b1")).toEqual({ kind: "bot", ref: "b1", trusted: false });
    expect(parseOrigin("workflow:run/step:x")).toEqual({ kind: "workflow", ref: "run/step:x", trusted: false });
    expect(parseOrigin("")).toEqual({ kind: "", ref: "", trusted: false });
    expect(parseOrigin(":x")).toEqual({ kind: "", ref: "x", trusted: false });
  });

  it("names a message's author", () => {
    expect(author({ role: "reply", origin: "bot:b1" }, "Billing")).toBe("Billing");
    expect(author({ role: "in", origin: "person", actor: "token:alice" }, "Billing")).toBe("alice");
    expect(author({ role: "in", origin: "person" }, "Billing")).toBe("A person");
    expect(author({ role: "in", origin: "bot:b1", actor: "support" }, "Billing")).toBe("Bot support");
    expect(author({ role: "in", origin: "bot:b1" }, "Billing")).toBe("Bot b1");
    expect(author({ role: "in", origin: "workflow:r1/ask" }, "Billing")).toBe("Workflow r1/ask");
    expect(author({ role: "in", origin: "workflow", actor: "nightly" }, "Billing")).toBe("Workflow nightly");
    expect(author({ role: "in", origin: "workflow" }, "Billing")).toBe("Workflow");
    expect(author({ role: "in", origin: "alien:x" }, "Billing")).toBe("alien:x");
    expect(author({ role: "in", origin: "" }, "Billing")).toBe("Unknown");
  });

  it("shows a principal by name", () => {
    expect(displayActor("token:alice")).toBe("alice");
    expect(displayActor("ops")).toBe("ops");
    expect(displayActor("ci-token:x")).toBe("ci-token:x");
    expect(displayActor("unknown")).toBe("A person");
    expect(displayActor("token:")).toBe("A person");
    expect(displayActor("")).toBe("A person");
  });

  it("cuts a message to its first line", () => {
    expect(firstLine("  hello\nworld")).toBe("hello");
    expect(firstLine("hello   \nworld")).toBe("hello");
    expect(firstLine("\n\nhello")).toBe("hello");
    expect(firstLine("abcdef", 4)).toBe("abc…");
    expect(firstLine("abcd", 4)).toBe("abcd");
    expect(firstLine("")).toBe("");
  });
});
