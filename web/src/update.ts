// Updates (ADR 0060): the daemon's update routes, its event stream, and
// the rules for what the banner says. The daemon decides everything; the
// UI only shows its state and forwards Install now and Skip this version.

import { request } from "./api";

export interface UpdateInstallRecord {
  version: string;
  from?: string;
  outcome: "installed" | "rolled_back" | "failed";
  error?: string;
  at?: string;
}

export interface UpdateStatus {
  current: string;
  latest?: string;
  available: boolean;
  notes_url?: string;
  checked_at?: string;
  last_success?: string;
  last_error?: string;
  skipped?: string;
  failed?: string;
  pending?: string;
  pending_since?: string;
  waiting?: string;
  manual?: boolean;
  last_install?: UpdateInstallRecord;
  policy: { auto: "off" | "notify" | "install"; channel: string; checks: boolean; window?: string };
  install: { mode: "self" | "package_manager" | "unsupported"; command?: string; reason?: string };
}

export const updateApi = {
  status: () => request<UpdateStatus>("GET", "/api/v1/update"),
  check: () => request<UpdateStatus>("POST", "/api/v1/update/check"),
  install: () => request<UpdateStatus>("POST", "/api/v1/update/install"),
  skip: (version: string) => request<UpdateStatus>("POST", "/api/v1/update/skip", { version }),
};

// subscribeUpdate follows the daemon's update state over SSE, which is
// how the UI sees a new version come up after an install. The browser
// retries a dropped connection by itself, but gives up on an error
// answer, such as one from a daemon still starting; the stream is then
// opened again after retryMs.
export function subscribeUpdate(onStatus: (s: UpdateStatus) => void, retryMs = 3000): () => void {
  let es: EventSource | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let closed = false;
  const open = () => {
    const s = new EventSource("/api/v1/update/events", { withCredentials: true });
    es = s;
    s.addEventListener("update", (m) => {
      try {
        onStatus(JSON.parse((m as MessageEvent).data));
      } catch {
        /* a broken event is skipped; the next one carries the whole state */
      }
    });
    s.onerror = () => {
      if (s.readyState !== EventSource.CLOSED || closed) return;
      timer = setTimeout(open, retryMs);
    };
  };
  open();
  return () => {
    closed = true;
    clearTimeout(timer);
    es?.close();
  };
}

// The log a rolled-back install points at: the new daemon wrote its
// startup there before the watcher gave up on it.
export const DAEMON_LOG = "~/.icaro/logs/daemon.log";

export type Banner =
  // The daemon came back on another version than this page was loaded
  // from: the page's own code is stale.
  | { kind: "updated"; version: string }
  | { kind: "rolled_back"; key: string; version: string; from?: string; error?: string }
  | { kind: "pending"; version: string; waiting?: string }
  | {
      kind: "available";
      version: string;
      current: string;
      notes?: string;
      // How it can be installed: from here, with the package manager's
      // command, or not at all (with the daemon's reason).
      action: { type: "install" } | { type: "command"; command: string } | { type: "manual"; reason: string };
    };

// banner says what the update banner shows for s, or nothing. loadedOn is
// the version the page was loaded from; dismissed holds the rolled-back
// notices the user closed.
export function banner(s: UpdateStatus | undefined, loadedOn: string | undefined, dismissed: Set<string>): Banner | undefined {
  if (!s) return undefined;
  if (loadedOn && s.current && s.current !== loadedOn) return { kind: "updated", version: s.current };
  const li = s.last_install;
  if (li && li.outcome === "rolled_back") {
    const key = rolledBackKey(li);
    if (!dismissed.has(key)) return { kind: "rolled_back", key, version: li.version, from: li.from, error: li.error };
  }
  if (s.pending) return { kind: "pending", version: s.pending, waiting: s.waiting };
  if (!s.available || !s.latest || s.latest === s.skipped) return undefined;
  return { kind: "available", version: s.latest, current: s.current, notes: s.notes_url, action: installAction(s) };
}

export function installAction(s: UpdateStatus): Extract<Banner, { kind: "available" }>["action"] {
  if (s.install.mode === "package_manager" && s.install.command) return { type: "command", command: s.install.command };
  if (s.install.mode !== "self") return { type: "manual", reason: s.install.reason || "this install cannot replace its own binary" };
  if (s.manual) return { type: "manual", reason: "this release must be installed by hand; read its release notes first" };
  return { type: "install" };
}

const rolledBackKey = (r: UpdateInstallRecord) => `${r.version}@${r.at ?? ""}`;

// waitingText says what a staged install waits for. The daemon's reasons
// are phrases ("a quiet moment", "the update window", ...).
export function waitingText(waiting: string | undefined): string {
  return `waiting for ${waiting || "a quiet moment"}`;
}

// outcomeText describes the last install for the Settings page.
export function outcomeText(r: UpdateInstallRecord): string {
  const from = r.from ? ` from ${r.from}` : "";
  switch (r.outcome) {
    case "installed":
      return `Installed ${r.version}${from}`;
    case "rolled_back":
      return `${r.version} did not start and was rolled back${r.from ? ` to ${r.from}` : ""}${r.error ? `: ${r.error}` : ""}`;
    default:
      return `Installing ${r.version} failed${r.error ? `: ${r.error}` : ""}`;
  }
}

export const policyText: Record<UpdateStatus["policy"]["auto"], string> = {
  off: "Off: no notices, nothing installed",
  notify: "Notify: show new releases, install only when asked",
  install: "Install: install new releases at a quiet moment",
};

type Store = Pick<Storage, "getItem" | "setItem">;

function local(): Store | undefined {
  try {
    return globalThis.localStorage;
  } catch {
    return undefined;
  }
}

const dismissedKey = "icaro.update.dismissed";

// loadDismissed returns the rolled-back notices this browser closed.
export function loadDismissed(store: Store | undefined = local()): Set<string> {
  try {
    const v: unknown = JSON.parse(store?.getItem(dismissedKey) ?? "[]");
    return new Set(Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : []);
  } catch {
    return new Set();
  }
}

// saveDismissed remembers them; the last few are enough.
export function saveDismissed(keys: Set<string>, store: Store | undefined = local()) {
  try {
    store?.setItem(dismissedKey, JSON.stringify([...keys].slice(-10)));
  } catch {
    /* storage is full or blocked: the notice comes back on reload */
  }
}
