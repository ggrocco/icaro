import { afterEach, describe, expect, it, vi } from "vitest";
import { api, botDesktopURL, desktopURL, newViewerID } from "./api";

describe("desktopURL", () => {
  it("uses ws on http and wss on https, on the page's own host", () => {
    expect(desktopURL("s 1", undefined, { protocol: "http:", host: "127.0.0.1:8787" })).toBe("ws://127.0.0.1:8787/api/v1/sessions/s%201/desktop");
    expect(desktopURL("abc", "v_1", { protocol: "https:", host: "icaro.example" })).toBe("wss://icaro.example/api/v1/sessions/abc/desktop?viewer=v_1");
  });

  it("opens a bot's computer screen the same way", () => {
    expect(botDesktopURL("scout bot", "v/1", { protocol: "http:", host: "127.0.0.1:8787" })).toBe(
      "ws://127.0.0.1:8787/api/v1/bots/scout%20bot/computer/desktop?viewer=v%2F1",
    );
    expect(botDesktopURL("scout", undefined, { protocol: "https:", host: "icaro.example" })).toBe("wss://icaro.example/api/v1/bots/scout/computer/desktop");
  });

  it("draws a new URL-safe viewer id each time", () => {
    const a = newViewerID();
    expect(a).toMatch(/^[A-Za-z0-9_-]{24}$/);
    expect(newViewerID()).not.toBe(a);
  });
});

describe("desktop control", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("takes and releases the lease for a viewer connection", async () => {
    const calls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (path: string, init: RequestInit) => {
        calls.push(`${init.method} ${path} ${init.body ?? ""}`);
        return new Response(JSON.stringify({ status: init.method === "POST" ? "active" : "ended", created_at: "" }), { status: 200 });
      }),
    );
    expect((await api.takeDesktop("s 1", "v_1")).status).toBe("active");
    expect((await api.releaseDesktop("s 1")).status).toBe("ended");
    expect(calls).toEqual(['POST /api/v1/sessions/s%201/desktop/control {"viewer":"v_1"}', "DELETE /api/v1/sessions/s%201/desktop/control "]);
  });
});

describe("vault api", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("lists entries and filters the audit, leaving out empty filters", async () => {
    const calls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (path: string) => {
        calls.push(path);
        const body = path.startsWith("/api/v1/vault/audit") ? { audit: [{ id: "1", action: "get", outcome: "ok", at: "" }] } : { entries: null };
        return new Response(JSON.stringify(body), { status: 200 });
      }),
    );
    expect(await api.vault()).toEqual([]);
    const rows = await api.vaultAudit({ entry: "gh", session: "", action: "get", limit: 5 });
    expect(rows[0].action).toBe("get");
    expect(await api.vaultAudit()).toHaveLength(1);
    expect(calls).toEqual(["/api/v1/vault", "/api/v1/vault/audit?entry=gh&action=get&limit=5", "/api/v1/vault/audit"]);
  });
});
