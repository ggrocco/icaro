import { terminal, type EventInfo, type ReporterInfo, type RunCheck, type RunInfo } from "./api";

// checkState is the badge a commit check shows on the run page: "off"
// when it is not reported, "pending" before its first report lands,
// otherwise the state last reported to the forge.
export function checkState(c: RunCheck): string {
  if (c.off) return "off";
  return c.state || "pending";
}

// checkNote explains a check that is off or whose reports are failing,
// or what its reporter chose (a fallback); empty otherwise.
export function checkNote(c: RunCheck): string {
  if (c.off) return c.off;
  if (c.error) {
    const n = c.attempts ?? 0;
    return `Last report failed${n > 1 ? ` (${n} attempts)` : ""}: ${c.error}`;
  }
  return c.note ?? "";
}

// checkLink is the check's page on the provider, when it is an https
// URL: the provider's answer is not trusted to be anything else.
export function checkLink(c: RunCheck): string | undefined {
  if (!c.url) return undefined;
  try {
    return new URL(c.url).protocol === "https:" ? c.url : undefined;
  } catch {
    return undefined;
  }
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

// defaultReporter is the reporter a checks block without one gets: the
// default, or the only one.
export function defaultReporter(reporters: Record<string, ReporterInfo> | undefined): ReporterInfo | undefined {
  const all = Object.values(reporters ?? {});
  return all.find((r) => r.default) ?? (all.length === 1 ? all[0] : undefined);
}

// suggestTarget proposes a checks block's target from the workflow's
// trigger events of the same integration: a target field takes the event
// field of the same name, or head_<name> (sha -> head_sha). Fields with
// no match are left empty for the author.
export function suggestTarget(reporter: ReporterInfo, events: EventInfo[]): Record<string, string> {
  const out: Record<string, string> = {};
  for (const k of Object.keys(reporter.target).sort()) {
    const hit = [k, `head_${k}`].find((f) => events.length > 0 && events.every((e) => e.fields.includes(f)));
    out[k] = hit ? `\${{ trigger.${hit} }}` : "";
  }
  return out;
}
