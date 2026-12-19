import { terminal, type RunCheck, type RunInfo } from "./api";

// checkState is the badge a commit check shows on the run page: "off"
// when it is not reported, "pending" before its first report lands,
// otherwise the state last reported to the forge.
export function checkState(c: RunCheck): string {
  if (c.off) return "off";
  return c.state || "pending";
}

// checkNote explains a check that is off or whose reports are failing;
// empty for a healthy check.
export function checkNote(c: RunCheck): string {
  if (c.off) return c.off;
  if (c.error) {
    const n = c.attempts ?? 0;
    return `Last report failed${n > 1 ? ` (${n} attempts)` : ""}: ${c.error}`;
  }
  return "";
}

const done = new Set(["succeeded", "failed", "cancelled", "skipped"]);

// checksSettling says a finished run still has checks whose final report
// has not landed: the reporter sends it after the run's last event, so
// the page fetches the run again until it has. A check that is off or
// failing waits on a person or on the reporter's backoff, not on a fetch.
export function checksSettling(run: RunInfo): boolean {
  if (!terminal(run.status)) return false;
  return (run.checks ?? []).some((c) => !c.off && !c.error && !done.has(c.state));
}
