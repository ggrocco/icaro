import { describe, expect, it } from "vitest";
import type { EventInfo, ReporterInfo, RunCheck, RunInfo } from "./api";
import { checkLink, checkNote, checkState, checksSettling, defaultReporter, suggestTarget } from "./checks";

const base: RunCheck = { integration: "github", reporter: "statuses", name: "icaro / ci", state: "running", updated_at: "" };

describe("checks", () => {
  it("shows the reported state", () => {
    expect(checkState(base)).toBe("running");
    expect(checkNote(base)).toBe("");
  });
  it("shows pending before the first report", () => {
    expect(checkState({ ...base, state: "" })).toBe("pending");
  });
  it("explains an off check", () => {
    const c = { ...base, off: "target sha renders empty", error: "x" };
    expect(checkState(c)).toBe("off");
    expect(checkNote(c)).toBe("target sha renders empty");
  });
  it("explains failing reports", () => {
    expect(checkNote({ ...base, error: "HTTP 403" })).toBe("Last report failed: HTTP 403");
    expect(checkNote({ ...base, error: "HTTP 403", attempts: 1 })).toBe("Last report failed: HTTP 403");
    expect(checkNote({ ...base, error: "HTTP 502", attempts: 4 })).toBe("Last report failed (4 attempts): HTTP 502");
  });
});

describe("checksSettling", () => {
  const run = (status: string, checks?: RunCheck[]): RunInfo => ({ id: "r", workflow: "w", version: 1, status, trigger_kind: "manual", created_at: "", checks });
  it("waits for a finished run's final reports", () => {
    expect(checksSettling(run("succeeded", [base]))).toBe(true);
    expect(checksSettling(run("succeeded", [{ ...base, state: "" }]))).toBe(true);
  });
  it("stops once every check is final, off or failing", () => {
    expect(checksSettling(run("succeeded", [{ ...base, state: "succeeded" }]))).toBe(false);
    expect(checksSettling(run("failed", [{ ...base, off: "x" }, { ...base, error: "y" }]))).toBe(false);
    expect(checksSettling(run("succeeded"))).toBe(false);
  });
  it("leaves a live run to its stream", () => {
    expect(checksSettling(run("running", [base]))).toBe(false);
  });
});

describe("check runs", () => {
  it("shows what the reporter chose", () => {
    expect(checkNote({ ...base, note: "reports through statuses: check-runs needs the GitHub App" })).toBe(
      "reports through statuses: check-runs needs the GitHub App",
    );
    expect(checkNote({ ...base, note: "x", error: "HTTP 500" })).toBe("Last report failed: HTTP 500");
  });
  it("links only to https pages", () => {
    expect(checkLink(base)).toBeUndefined();
    expect(checkLink({ ...base, url: "https://github.com/acme/app/runs/4" })).toBe("https://github.com/acme/app/runs/4");
    expect(checkLink({ ...base, url: "javascript:alert(1)" })).toBeUndefined();
    expect(checkLink({ ...base, url: "http://github.com/x" })).toBeUndefined();
    expect(checkLink({ ...base, url: "not a url" })).toBeUndefined();
  });
});

describe("checks block authoring", () => {
  const runs: ReporterInfo = {
    integration: "github",
    name: "check-runs",
    default: true,
    fallback: "statuses",
    target: { repo: { type: "string", required: true }, sha: { type: "string", required: true }, ref: { type: "string" } },
  };
  const statuses: ReporterInfo = { integration: "github", name: "statuses", target: {} };
  const pr: EventInfo = { integration: "github", event: "pull_request.opened", fields: ["repo", "head_sha", "title"] };
  const push: EventInfo = { integration: "github", event: "push", fields: ["repo", "after"] };
  it("finds the default reporter, or the only one", () => {
    expect(defaultReporter({ "check-runs": runs, statuses })?.name).toBe("check-runs");
    expect(defaultReporter({ statuses })?.name).toBe("statuses");
    expect(defaultReporter({ a: statuses, b: { ...statuses, name: "b" } })).toBeUndefined();
    expect(defaultReporter(undefined)).toBeUndefined();
  });
  it("prefills the target from every trigger's fields", () => {
    expect(suggestTarget(runs, [pr])).toEqual({ ref: "", repo: "${{ trigger.repo }}", sha: "${{ trigger.head_sha }}" });
    // A field only some triggers carry is left for the author.
    expect(suggestTarget(runs, [pr, push])).toEqual({ ref: "", repo: "${{ trigger.repo }}", sha: "" });
    expect(suggestTarget(runs, [])).toEqual({ ref: "", repo: "", sha: "" });
  });
});
