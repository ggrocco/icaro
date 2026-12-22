// User accounts and strong sign-in (ADR 0062): passkeys through the
// browser's WebAuthn API, with a one-time code plus an authenticator (TOTP)
// code as the fallback. The daemon speaks WebAuthn JSON with base64url
// binary fields; this module converts to and from the ArrayBuffers the
// browser API takes and returns.

import { request } from "./api";

export type AuthMode = "token" | "accounts";

// An OpenID provider the sign-in page offers (ADR 0064).
export interface Provider {
  name: string;
  label: string;
}

export interface AuthInfo {
  mode: AuthMode;
  providers: Provider[];
}

// A user's link to an OpenID provider; bound once a sign-in there used it.
export interface Identity {
  provider: string;
  email: string;
  bound: boolean;
  last_used_at?: string;
}

export interface AccountUser {
  name: string;
  display_name?: string;
  scope: string;
  status: "pending" | "active" | "disabled";
  created_at: string;
  last_login_at?: string;
  locked_until?: string;
  passkeys: number;
  totp: boolean;
  recovery_codes: number;
  identities?: Identity[] | null;
}

export interface AccountPasskey {
  id: string;
  name: string;
  created_at: string;
  last_used_at?: string;
  synced: boolean;
}

export interface Account extends AccountUser {
  passkey_list: AccountPasskey[];
  method: string;
  signed_in_at: string;
  recent: boolean;
}

export interface SignedIn {
  name: string;
  scope: string;
  method: string;
  recovery_codes?: string[];
}

export interface UserCreated {
  user: AccountUser;
  enroll_code: string;
  enroll_url: string;
  expires_in_seconds: number;
}

// The daemon's WebAuthn options, binary fields as base64url.
export interface CredentialDescJSON {
  type: "public-key";
  id: string;
  transports?: string[];
}

export interface CreationOptionsJSON {
  challenge: string;
  rp: { id: string; name: string };
  user: { id: string; name: string; displayName: string };
  pubKeyCredParams: { type: "public-key"; alg: number }[];
  timeout: number;
  excludeCredentials: CredentialDescJSON[] | null;
  authenticatorSelection: { residentKey: ResidentKeyRequirement; requireResidentKey: boolean; userVerification: UserVerificationRequirement };
  attestation: AttestationConveyancePreference;
}

export interface RequestOptionsJSON {
  challenge: string;
  timeout: number;
  rpId: string;
  allowCredentials: CredentialDescJSON[] | null;
  userVerification: UserVerificationRequirement;
}

export interface RegistrationJSON {
  id: string;
  rawId: string;
  type: string;
  response: { clientDataJSON: string; attestationObject: string; transports: string[] };
}

export interface AssertionJSON {
  id: string;
  rawId: string;
  type: string;
  response: { clientDataJSON: string; authenticatorData: string; signature: string; userHandle: string };
}

// toB64url encodes bytes as unpadded base64url.
export function toB64url(buf: ArrayBuffer | ArrayBufferView): string {
  const bytes = buf instanceof ArrayBuffer ? new Uint8Array(buf) : new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength);
  let s = "";
  for (const b of bytes) s += String.fromCharCode(b);
  return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

// fromB64url decodes base64url, padded or not.
export function fromB64url(s: string): ArrayBuffer {
  const b64 = s.replace(/-/g, "+").replace(/_/g, "/").replace(/=+$/, "");
  const bin = atob(b64 + "===".slice((b64.length + 3) % 4));
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out.buffer;
}

const descs = (l: CredentialDescJSON[] | null | undefined): PublicKeyCredentialDescriptor[] =>
  (l ?? []).map((d) => ({ type: d.type, id: fromB64url(d.id), transports: d.transports as AuthenticatorTransport[] | undefined }));

export function creationOptions(o: CreationOptionsJSON): PublicKeyCredentialCreationOptions {
  return {
    challenge: fromB64url(o.challenge),
    rp: o.rp,
    user: { id: fromB64url(o.user.id), name: o.user.name, displayName: o.user.displayName },
    pubKeyCredParams: o.pubKeyCredParams,
    timeout: o.timeout,
    excludeCredentials: descs(o.excludeCredentials),
    authenticatorSelection: o.authenticatorSelection,
    attestation: o.attestation,
  };
}

export function requestOptions(o: RequestOptionsJSON): PublicKeyCredentialRequestOptions {
  return {
    challenge: fromB64url(o.challenge),
    timeout: o.timeout,
    rpId: o.rpId,
    allowCredentials: descs(o.allowCredentials),
    userVerification: o.userVerification,
  };
}

export function registrationJSON(c: PublicKeyCredential): RegistrationJSON {
  const r = c.response as AuthenticatorAttestationResponse;
  return {
    id: c.id,
    rawId: toB64url(c.rawId),
    type: c.type,
    response: {
      clientDataJSON: toB64url(r.clientDataJSON),
      attestationObject: toB64url(r.attestationObject),
      transports: typeof r.getTransports === "function" ? r.getTransports() : [],
    },
  };
}

export function assertionJSON(c: PublicKeyCredential): AssertionJSON {
  const r = c.response as AuthenticatorAssertionResponse;
  return {
    id: c.id,
    rawId: toB64url(c.rawId),
    type: c.type,
    response: {
      clientDataJSON: toB64url(r.clientDataJSON),
      authenticatorData: toB64url(r.authenticatorData),
      signature: toB64url(r.signature),
      userHandle: r.userHandle ? toB64url(r.userHandle) : "",
    },
  };
}

// passkeysSupported says whether this browser can make and use passkeys.
export const passkeysSupported = () => typeof window !== "undefined" && "PublicKeyCredential" in window && !!navigator.credentials;

// createPasskey runs the browser's registration ceremony.
export async function createPasskey(o: CreationOptionsJSON, creds: Pick<CredentialsContainer, "create"> = navigator.credentials) {
  const c = (await creds.create({ publicKey: creationOptions(o) })) as PublicKeyCredential | null;
  if (!c) throw new Error("No passkey was created.");
  return registrationJSON(c);
}

// getPasskey runs the browser's sign-in ceremony.
export async function getPasskey(o: RequestOptionsJSON, creds: Pick<CredentialsContainer, "get"> = navigator.credentials) {
  const c = (await creds.get({ publicKey: requestOptions(o) })) as PublicKeyCredential | null;
  if (!c) throw new Error("No passkey was chosen.");
  return assertionJSON(c);
}

// codeFromRoute reads the one-time code in #/signin/<code> or
// #/enroll/<code>. Codes travel in the fragment, which the browser never
// sends to the daemon or puts in a Referer.
export const codeFromRoute = (route: string[], page: "signin" | "enroll") => (route[0] === page && route[1] ? route[1] : "");

// methodLabel names how a session signed in.
export const methodLabel = (m: string) => {
  const known: Record<string, string> = {
    passkey: "Passkey",
    "login-code+totp": "One-time code and authenticator",
    "recovery+totp": "Recovery code and authenticator",
  };
  if (known[m]) return known[m];
  // oidc:<provider> or oidc:<provider>+passkey (a step-up).
  const o = /^oidc:([a-z0-9-]+)(\+passkey)?$/.exec(m);
  if (o) return o[2] ? `${o[1]} and passkey` : o[1];
  return m;
};

// oidcStartURL is where the sign-in page sends the browser for a
// provider: a top-level navigation, so the daemon can set the cookie that
// binds the sign-in to this browser.
export const oidcStartURL = (provider: string) => `/api/v1/auth/oidc/${encodeURIComponent(provider)}/start`;

// oidcRoute reads the route the provider's callback sends the browser to:
// #/oidc/stepup/<token>, #/oidc/failed or #/oidc/unavailable.
export const oidcRoute = (route: string[]): { stepUp?: string; failed?: "failed" | "unavailable" } => {
  if (route[0] !== "oidc") return {};
  if (route[1] === "stepup" && route[2]) return { stepUp: route[2] };
  if (route[1] === "failed" || route[1] === "unavailable") return { failed: route[1] };
  return {};
};

const u = (name: string) => `/api/v1/users/${encodeURIComponent(name)}`;

export const accounts = {
  mode: () => request<{ mode: AuthMode }>("GET", "/api/v1/auth/mode").then((r) => r.mode),
  info: () =>
    request<{ mode: AuthMode; providers?: Provider[] | null }>("GET", "/api/v1/auth/mode").then(
      (r): AuthInfo => ({ mode: r.mode, providers: r.providers ?? [] }),
    ),
  stepUpBegin: (token: string) => request<{ flow: string; options: RequestOptionsJSON }>("POST", "/api/v1/auth/oidc/stepup/begin", { token }),
  stepUpFinish: (flow: string, credential: AssertionJSON) =>
    request<SignedIn>("POST", "/api/v1/auth/oidc/stepup/finish", {
      flow,
      credential,
    }),
  enrollBegin: (code: string) =>
    request<{ flow: string; name: string; display_name?: string; options: CreationOptionsJSON; totp_secret: string; totp_uri: string }>(
      "POST",
      "/api/v1/auth/enroll/begin",
      { code },
    ),
  enrollFinish: (f: { code: string; flow: string; credential: RegistrationJSON; passkey_name: string; totp: string }) =>
    request<SignedIn>("POST", "/api/v1/auth/enroll/finish", f),
  passkeyBegin: () => request<{ flow: string; options: RequestOptionsJSON }>("POST", "/api/v1/auth/passkey/begin"),
  passkeyFinish: (flow: string, credential: AssertionJSON) => request<SignedIn>("POST", "/api/v1/auth/passkey/finish", { flow, credential }),
  fallback: (name: string, code: string, totp: string) => request<SignedIn>("POST", "/api/v1/auth/fallback", { name, code, totp }),

  account: () => request<Account>("GET", "/api/v1/account"),
  addPasskeyBegin: () => request<{ flow: string; options: CreationOptionsJSON }>("POST", "/api/v1/account/passkeys/begin"),
  addPasskeyFinish: (flow: string, name: string, credential: RegistrationJSON) =>
    request<AccountPasskey>("POST", "/api/v1/account/passkeys/finish", { flow, name, credential }),
  removePasskey: (id: string) => request<void>("DELETE", `/api/v1/account/passkeys/${encodeURIComponent(id)}`),
  totpBegin: () => request<{ flow: string; secret: string; uri: string }>("POST", "/api/v1/account/totp/begin"),
  totpFinish: (flow: string, code: string) => request<void>("POST", "/api/v1/account/totp/finish", { flow, code }),
  regenerateRecovery: () => request<{ recovery_codes: string[] }>("POST", "/api/v1/account/recovery-codes").then((r) => r.recovery_codes),

  users: () => request<{ users: AccountUser[] | null }>("GET", "/api/v1/users").then((r) => r.users ?? []),
  createUser: (n: { name: string; display_name: string; scope: string }) => request<UserCreated>("POST", "/api/v1/users", n),
  updateUser: (name: string, p: { scope?: string; display_name?: string }) => request<AccountUser>("PATCH", u(name), p),
  disableUser: (name: string) => request<AccountUser>("POST", u(name) + "/disable"),
  enableUser: (name: string) => request<AccountUser>("POST", u(name) + "/enable"),
  resetUser: (name: string) => request<UserCreated>("POST", u(name) + "/reset"),
  deleteUser: (name: string) => request<void>("DELETE", u(name)),
  linkIdentity: (name: string, provider: string, email: string) => request<AccountUser>("POST", u(name) + "/identities", { provider, email }),
  unlinkIdentity: (name: string, provider: string) => request<AccountUser>("DELETE", `${u(name)}/identities/${encodeURIComponent(provider)}`),
};
