import { describe, expect, it } from "vitest";
import type { RunCheck, RunInfo } from "./api";
import { checkNote, checkState, checksSettling } from "./checks";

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
