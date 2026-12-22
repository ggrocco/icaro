import { afterEach, describe, expect, it, vi } from "vitest";
import {
  accounts,
  assertionJSON,
  codeFromRoute,
  createPasskey,
  creationOptions,
  fromB64url,
  getPasskey,
  methodLabel,
  oidcRoute,
  oidcStartURL,
  registrationJSON,
  requestOptions,
  toB64url,
  type CreationOptionsJSON,
  type RequestOptionsJSON,
} from "./accounts";

const bytes = (...b: number[]) => new Uint8Array(b).buffer;
const arr = (b: ArrayBuffer | BufferSource) => Array.from(new Uint8Array(b as ArrayBuffer));

describe("base64url", () => {
  it("round-trips every length without padding", () => {
    for (let n = 0; n < 40; n++) {
      const b = new Uint8Array(n).map((_, i) => (i * 37 + 251) & 0xff);
      const s = toB64url(b);
      expect(s).toMatch(/^[A-Za-z0-9_-]*$/);
      expect(arr(fromB64url(s))).toEqual(Array.from(b));
    }
  });

  it("uses the URL-safe alphabet and accepts padding", () => {
    expect(toB64url(bytes(0xfb, 0xff))).toBe("-_8");
    expect(arr(fromB64url("-_8="))).toEqual([0xfb, 0xff]);
    expect(toB64url(new Uint8Array([1, 2, 3, 4]).subarray(1, 3))).toBe("AgM");
  });
});

const creation: CreationOptionsJSON = {
  challenge: "AQID",
  rp: { id: "localhost", name: "Ícaro" },
  user: { id: "BAU", name: "ana", displayName: "Ana" },
  pubKeyCredParams: [{ type: "public-key", alg: -7 }],
  timeout: 300000,
  excludeCredentials: [{ type: "public-key", id: "Bw", transports: ["internal"] }],
  authenticatorSelection: { residentKey: "required", requireResidentKey: true, userVerification: "required" },
  attestation: "none",
};

const req: RequestOptionsJSON = { challenge: "CQo", timeout: 300000, rpId: "localhost", allowCredentials: null, userVerification: "required" };

describe("options", () => {
  it("decodes the binary fields of creation options", () => {
    const o = creationOptions(creation);
    expect(arr(o.challenge)).toEqual([1, 2, 3]);
    expect(arr(o.user.id)).toEqual([4, 5]);
    expect(o.user.name).toBe("ana");
    expect(o.rp).toEqual({ id: "localhost", name: "Ícaro" });
    expect(arr(o.excludeCredentials![0].id)).toEqual([7]);
    expect(o.excludeCredentials![0].transports).toEqual(["internal"]);
    expect(o.authenticatorSelection?.userVerification).toBe("required");
    expect(creationOptions({ ...creation, excludeCredentials: null }).excludeCredentials).toEqual([]);
  });

  it("decodes request options", () => {
    const o = requestOptions(req);
    expect(arr(o.challenge)).toEqual([9, 10]);
    expect(o.rpId).toBe("localhost");
    expect(o.allowCredentials).toEqual([]);
    expect(o.userVerification).toBe("required");
  });
});

const registration = (transports = true) =>
  ({
    id: "AQ",
    rawId: bytes(1),
    type: "public-key",
    response: {
      clientDataJSON: bytes(2),
      attestationObject: bytes(3),
      ...(transports ? { getTransports: () => ["internal", "hybrid"] } : {}),
    },
  }) as unknown as PublicKeyCredential;

const assertion = (handle: ArrayBuffer | null) =>
  ({
    id: "AQ",
    rawId: bytes(1),
    type: "public-key",
    response: { clientDataJSON: bytes(2), authenticatorData: bytes(3), signature: bytes(4), userHandle: handle },
  }) as unknown as PublicKeyCredential;

describe("credentials", () => {
  it("serializes a registration as the daemon reads it", () => {
    expect(registrationJSON(registration())).toEqual({
      id: "AQ",
      rawId: "AQ",
      type: "public-key",
      response: { clientDataJSON: "Ag", attestationObject: "Aw", transports: ["internal", "hybrid"] },
    });
    expect(registrationJSON(registration(false)).response.transports).toEqual([]);
  });

  it("serializes an assertion, with or without a user handle", () => {
    expect(assertionJSON(assertion(bytes(5)))).toEqual({
      id: "AQ",
      rawId: "AQ",
      type: "public-key",
      response: { clientDataJSON: "Ag", authenticatorData: "Aw", signature: "BA", userHandle: "BQ" },
    });
    expect(assertionJSON(assertion(null)).response.userHandle).toBe("");
  });

  it("runs the browser ceremonies", async () => {
    const create = vi.fn().mockResolvedValue(registration());
    expect((await createPasskey(creation, { create })).rawId).toBe("AQ");
    expect(arr(create.mock.calls[0][0].publicKey.challenge)).toEqual([1, 2, 3]);
    const get = vi.fn().mockResolvedValue(assertion(bytes(5)));
    expect((await getPasskey(req, { get })).response.userHandle).toBe("BQ");
    expect(get.mock.calls[0][0].publicKey.rpId).toBe("localhost");
  });

  it("fails when the browser returns no credential", async () => {
    await expect(createPasskey(creation, { create: vi.fn().mockResolvedValue(null) })).rejects.toThrow("No passkey was created.");
    await expect(getPasskey(req, { get: vi.fn().mockResolvedValue(null) })).rejects.toThrow("No passkey was chosen.");
  });
});

describe("routes and labels", () => {
  it("reads one-time codes from the fragment route", () => {
    expect(codeFromRoute(["signin", "icu_abc"], "signin")).toBe("icu_abc");
    expect(codeFromRoute(["enroll", "ice_abc"], "signin")).toBe("");
    expect(codeFromRoute(["enroll"], "enroll")).toBe("");
    expect(codeFromRoute(["enroll", "ice_abc"], "enroll")).toBe("ice_abc");
  });

  it("names sign-in methods", () => {
    expect(methodLabel("passkey")).toBe("Passkey");
    expect(methodLabel("recovery+totp")).toBe("Recovery code and authenticator");
    expect(methodLabel("login-code+totp")).toBe("One-time code and authenticator");
    expect(methodLabel("other")).toBe("other");
    expect(methodLabel("oidc:okta")).toBe("okta");
    expect(methodLabel("oidc:okta+passkey")).toBe("okta and passkey");
    expect(methodLabel("oidc:Bad")).toBe("oidc:Bad");
  });

  it("routes OpenID sign-ins", () => {
    expect(oidcStartURL("a b")).toBe("/api/v1/auth/oidc/a%20b/start");
    expect(oidcRoute(["oidc", "stepup", "icf_x"])).toEqual({ stepUp: "icf_x" });
    expect(oidcRoute(["oidc", "stepup"])).toEqual({});
    expect(oidcRoute(["oidc", "failed"])).toEqual({ failed: "failed" });
    expect(oidcRoute(["oidc", "unavailable"])).toEqual({
      failed: "unavailable",
    });
    expect(oidcRoute(["oidc", "other"])).toEqual({});
    expect(oidcRoute(["runs"])).toEqual({});
  });
});

describe("accounts api", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("calls the routes with the CSRF header", async () => {
    const calls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (path: string, init: RequestInit) => {
        const h = init.headers as Record<string, string>;
        calls.push(`${init.method} ${path}${init.body ? " " + init.body : ""}${h["X-Icaro-CSRF"] ? " csrf" : ""}`);
        if (path === "/api/v1/auth/mode")
          return new Response(
            JSON.stringify({
              mode: "accounts",
              providers: calls.length > 1 ? null : [{ name: "okta", label: "Okta" }],
            }),
          );
        if (path === "/api/v1/users" && init.method === "GET") return new Response(JSON.stringify({ users: null }));
        if (path === "/api/v1/account/recovery-codes") return new Response(JSON.stringify({ recovery_codes: ["a"] }));
        if (init.method === "DELETE" || path.endsWith("totp/finish")) return new Response(null, { status: 204 });
        return new Response("{}");
      }),
    );
    expect(await accounts.mode()).toBe("accounts");
    expect(await accounts.info()).toEqual({ mode: "accounts", providers: [] });
    expect(await accounts.users()).toEqual([]);
    expect(await accounts.regenerateRecovery()).toEqual(["a"]);
    await accounts.fallback("ana", "icu_x", "123456");
    await accounts.enrollBegin("ice_x");
    await accounts.passkeyBegin();
    await accounts.account();
    await accounts.totpFinish("icf_1", "123456");
    await accounts.removePasskey("a/b");
    await accounts.updateUser("a b", { scope: "read" });
    await accounts.disableUser("ana");
    await accounts.enableUser("ana");
    await accounts.resetUser("ana");
    await accounts.deleteUser("ana");
    await accounts.linkIdentity("ana", "okta", "ana@example.com");
    await accounts.unlinkIdentity("ana", "a/b");
    await accounts.stepUpBegin("icf_t");
    await accounts.stepUpFinish("icf_f", {
      id: "i",
      rawId: "i",
      type: "public-key",
      response: {
        clientDataJSON: "",
        authenticatorData: "",
        signature: "",
        userHandle: "",
      },
    });
    expect(calls).toEqual([
      "GET /api/v1/auth/mode",
      "GET /api/v1/auth/mode",
      "GET /api/v1/users",
      "POST /api/v1/account/recovery-codes csrf",
      'POST /api/v1/auth/fallback {"name":"ana","code":"icu_x","totp":"123456"} csrf',
      'POST /api/v1/auth/enroll/begin {"code":"ice_x"} csrf',
      "POST /api/v1/auth/passkey/begin csrf",
      "GET /api/v1/account",
      'POST /api/v1/account/totp/finish {"flow":"icf_1","code":"123456"} csrf',
      "DELETE /api/v1/account/passkeys/a%2Fb csrf",
      'PATCH /api/v1/users/a%20b {"scope":"read"} csrf',
      "POST /api/v1/users/ana/disable csrf",
      "POST /api/v1/users/ana/enable csrf",
      "POST /api/v1/users/ana/reset csrf",
      "DELETE /api/v1/users/ana csrf",
      'POST /api/v1/users/ana/identities {"provider":"okta","email":"ana@example.com"} csrf',
      "DELETE /api/v1/users/ana/identities/a%2Fb csrf",
      'POST /api/v1/auth/oidc/stepup/begin {"token":"icf_t"} csrf',
      expect.stringMatching(/^POST \/api\/v1\/auth\/oidc\/stepup\/finish \{"flow":"icf_f".* csrf$/),
    ]);
  });
});
