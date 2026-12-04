import { afterEach, describe, expect, it, vi } from "vitest";
import { api, desktopURL } from "./api";

describe("desktopURL", () => {
  it("uses ws on http and wss on https, on the page's own host", () => {
    expect(desktopURL("s 1", { protocol: "http:", host: "127.0.0.1:8787" })).toBe("ws://127.0.0.1:8787/api/v1/sessions/s%201/desktop");
    expect(desktopURL("abc", { protocol: "https:", host: "icaro.example" })).toBe("wss://icaro.example/api/v1/sessions/abc/desktop");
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
