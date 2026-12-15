import type { GitHubAppFlow, GitHubAppStatus, GitHubInstallation, IntegrationInfo } from "./api";

// hasGitHubApp says an integration authenticates as a GitHub App, so its
// page offers the App setup (ADR 0041). The summary lists auth as
// "<ref>: <kind> ...".
export function hasGitHubApp(info: IntegrationInfo): boolean {
  return (info.auth ?? []).some((a) => /^[^:]+: github-app\b/.test(a));
}

// installationState is an installation's badge.
export function installationState(i: GitHubInstallation): string {
  if (i.removed) return "removed";
  if (i.suspended) return "suspended";
  return "active";
}

// appMode describes the auth the integration's actions use.
export function appMode(st: GitHubAppStatus): string {
  switch (st.mode) {
    case "app":
      return `GitHub App ${st.app?.slug || st.app_id || ""} on ${st.host}`.replace("  ", " ");
    case "token":
      return `Token (${st.integration}.token) on ${st.host}; no GitHub App`;
    default:
      return `No credentials on ${st.host}`;
  }
}

// webLink returns a link GitHub sent back only when it is http(s): the
// answer is not trusted to be anything else.
export function webLink(u: string | undefined): string | undefined {
  if (!u) return undefined;
  try {
    const p = new URL(u).protocol;
    return p === "https:" || p === "http:" ? u : undefined;
  } catch {
    return undefined;
  }
}

// waitFlow polls a Manifest flow until it is done or failed, or until
// stop says to give up. A flow the daemon no longer knows has expired.
export async function waitFlow(
  id: string,
  get: (id: string) => Promise<GitHubAppFlow>,
  sleep: (ms: number) => Promise<void>,
  stop: () => boolean,
  every = 2000,
): Promise<GitHubAppFlow | undefined> {
  while (!stop()) {
    await sleep(every);
    if (stop()) return undefined;
    let f: GitHubAppFlow;
    try {
      f = await get(id);
    } catch (e) {
      if ((e as { status?: number }).status === 404) throw new Error("The setup link expired before GitHub redirected back; start again.");
      throw e;
    }
    if (f.status === "done") return f;
    if (f.status === "failed") throw new Error(`GitHub App setup failed: ${f.error ?? "unknown error"}`);
  }
  return undefined;
}
