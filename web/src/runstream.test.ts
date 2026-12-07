import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { appendLog, subscribeRun, type RunEvent, type StepLog } from "./api";

const log = (step: string, attempt: number, offset: number, line: string) => ({ step, attempt, offset, line });

describe("appendLog", () => {
  it("appends lines in order", () => {
    let l: Record<string, StepLog> = {};
    l = appendLog(l, log("build", 1, 6, "hello"));
    l = appendLog(l, log("build", 1, 12, "world"));
    expect(l.build).toEqual({ attempt: 1, offset: 12, text: "hello\nworld\n" });
  });

  it("drops a backlog sent again after a reconnect", () => {
    let l: Record<string, StepLog> = {};
    for (const e of [log("build", 1, 6, "hello"), log("build", 1, 12, "world")]) l = appendLog(l, e);
    const before = l;
    // The reconnected stream sends the backlog from the start, then a new line.
    for (const e of [log("build", 1, 6, "hello"), log("build", 1, 12, "world")]) l = appendLog(l, e);
    expect(l).toBe(before); // nothing changed: no re-render
    l = appendLog(l, log("build", 1, 15, "ok"));
    expect(l.build.text).toBe("hello\nworld\nok\n");
  });

  it("keeps the latest attempt of each step", () => {
    let l: Record<string, StepLog> = {};
    l = appendLog(l, log("build", 1, 6, "first"));
    l = appendLog(l, log("test", 1, 3, "t1"));
    l = appendLog(l, log("build", 2, 7, "second"));
    expect(l.build).toEqual({ attempt: 2, offset: 7, text: "second\n" });
    expect(appendLog(l, log("build", 1, 99, "late"))).toBe(l);
    expect(l.test.text).toBe("t1\n");
  });
});

// FakeSource stands in for the browser's EventSource.
class FakeSource {
  static all: FakeSource[] = [];
  listeners: Record<string, ((m: Event) => void)[]> = {};
  onerror: (() => void) | null = null;
  closed = false;
  constructor(public url: string) {
    FakeSource.all.push(this);
  }
  addEventListener(type: string, fn: (m: Event) => void) {
    (this.listeners[type] ??= []).push(fn);
  }
  close() {
    this.closed = true;
  }
  emit(type: string, data: unknown) {
    for (const fn of this.listeners[type] ?? []) fn({ data: JSON.stringify(data) } as MessageEvent);
  }
}

describe("subscribeRun", () => {
  beforeEach(() => {
    FakeSource.all = [];
    vi.stubGlobal("EventSource", FakeSource);
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  const run = { id: "r1", workflow: "w", version: 1, status: "running" };

  it("reopens the stream after a resync", () => {
    const events: RunEvent[] = [];
    let errors = 0;
    const stop = subscribeRun("r1", (e) => events.push(e), () => errors++);
    expect(FakeSource.all).toHaveLength(1);
    FakeSource.all[0].emit("resync", {});
    expect(FakeSource.all[0].closed).toBe(true);
    expect(errors).toBe(1);
    vi.advanceTimersByTime(250);
    expect(FakeSource.all).toHaveLength(2);
    FakeSource.all[1].emit("log", { step: "build", attempt: 1, offset: 6, line: "hello" });
    expect(events).toEqual([{ type: "log", step: "build", attempt: 1, offset: 6, line: "hello" }]);
    stop();
    expect(FakeSource.all[1].closed).toBe(true);
  });

  it("does not reopen a stopped or finished stream", () => {
    const stop = subscribeRun("r1", () => {});
    FakeSource.all[0].emit("resync", {});
    stop();
    vi.advanceTimersByTime(1000);
    expect(FakeSource.all).toHaveLength(1);

    const events: RunEvent[] = [];
    subscribeRun("r2", (e) => events.push(e));
    FakeSource.all[1].emit("end", { ...run, status: "succeeded" });
    expect(FakeSource.all[1].closed).toBe(true);
    expect(events).toEqual([{ type: "status", run: { ...run, status: "succeeded" }, final: true }]);
    FakeSource.all[1].emit("resync", {});
    vi.advanceTimersByTime(1000);
    expect(FakeSource.all).toHaveLength(2);
  });
});
