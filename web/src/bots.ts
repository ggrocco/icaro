// Bots (ADR 0051, ADR 0052): the daemon's bot routes and the small rules
// the Bots page shows them by. Bots have no event stream; the page polls a
// thread while one of its deliveries is still on its way.

import { request, query, type Takeover } from "./api";

export type BotStatus = "active" | "paused" | "archived";

export interface Bot {
  id: string;
  name: string;
  display_name?: string;
  description?: string;
  profile: string;
  instructions?: string;
  // The computer profile of the bot's own browser (ADR 0053); none
  // without one.
  computer?: string;
  status: BotStatus;
  created_by?: string;
  created_at: string;
  updated_at: string;
}

export interface BotThread {
  id: string;
  bot_id: string;
  kind: "main" | "task";
  title?: string;
  key?: string;
  opened_by?: string;
  status: "open" | "closed";
  conversation_id?: string;
  created_at: string;
  last_activity_at: string;
}

// A message's origin is "person", "bot:<id>" or "workflow:<ref>"; only a
// person's text speaks for a person. role "reply" is the bot's answer.
export interface BotMessage {
  id: string;
  thread_id: string;
  role: "in" | "reply";
  body: string;
  attachments?: string[];
  reply_to?: string;
  origin: string;
  actor?: string;
  created_at: string;
  delivery?: BotDelivery;
}

export interface BotDelivery {
  id: string;
  bot_id: string;
  // The bot's name, in a listing across bots.
  bot?: string;
  thread_id: string;
  message_id: string;
  status: string;
  error?: string;
  reply_message_id?: string;
  turn_id?: string;
  parent_delivery_id?: string;
  root_delivery_id: string;
  depth: number;
  created_at: string;
  claimed_at?: string;
  started_at?: string;
  finished_at?: string;
  message?: BotMessage;
  reply?: BotMessage;
}

export interface BotThreadDetail extends BotThread {
  messages: BotMessage[];
}

export interface BotSendResult {
  thread: BotThread;
  message: BotMessage;
  delivery: BotDelivery;
}

export interface NewBot {
  name: string;
  display_name?: string;
  description?: string;
  profile: string;
  instructions?: string;
  computer?: string;
}

// A computer of "" removes the bot's computer.
export type BotChanges = Partial<Pick<Bot, "display_name" | "description" | "profile" | "instructions" | "computer">>;

// BotComputer is a bot's computer (ADR 0053): its own desktop and
// browser, which it drives only through the daemon's browser tools.
export interface BotComputer {
  id: string;
  owner_kind: string;
  owner_id: string;
  profile: string;
  status: string; // stopped, starting, running or failed
  runtime?: string;
  image?: string;
  error?: string;
  last_used_at?: string;
  created_at: string;
  updated_at: string;
}

// BotTab is a tab on a bot's computer. Each thread sees and drives only
// its own; people see every thread's.
export interface BotTab {
  tab: string;
  title?: string;
  origin?: string;
  url?: string;
  state: "open" | "closed" | "fenced";
  thread?: string;
  created_at: string;
  updated_at: string;
}

// BrowserLogLine is one browser tool call in a bot's browser log, redacted
// as it was written (ADR 0054).
export interface BrowserLogLine {
  time: string;
  delivery?: string;
  thread?: string;
  tool: string;
  tab?: string;
  origin?: string;
  target?: string;
  text?: string;
  step?: number;
  outcome: string;
}

export interface DeliveryQuery {
  thread?: string;
  status?: string[];
  origin?: string[];
  limit?: number;
}

const bot = (name: string) => `/api/v1/bots/${encodeURIComponent(name)}`;

const deliveryQuery = (q: DeliveryQuery) =>
  query({ thread: q.thread, status: q.status?.join(","), origin: q.origin?.join(","), limit: q.limit });

export const botsApi = {
  // list returns the bots (archived ones with all), the profiles bots
  // may run under (with none listed, bots are off) and the computer
  // profiles a bot may name.
  list: (all = false) =>
    request<{ bots: Bot[] | null; profiles?: string[] | null; computer_profiles?: string[] | null }>(
      "GET",
      "/api/v1/bots" + query({ all: all ? "true" : undefined }),
    ).then((r) => ({
      bots: r.bots ?? [],
      profiles: r.profiles ?? [],
      computerProfiles: r.computer_profiles ?? [],
    })),
  get: (name: string) => request<Bot>("GET", bot(name)),
  create: (b: NewBot) => request<Bot>("POST", "/api/v1/bots", b),
  update: (name: string, c: BotChanges) => request<Bot>("PATCH", bot(name), c),
  move: (name: string, action: "pause" | "resume" | "archive") => request<Bot>("POST", `${bot(name)}/${action}`),
  remove: (name: string) => request<void>("DELETE", bot(name)),
  resetLogin: (name: string) => request<{ changed: string[] | null }>("POST", `${bot(name)}/reset-login`).then((r) => r.changed ?? []),

  // send posts a person's message: to the main thread, to a thread id,
  // or to a new task thread with thread "new".
  send: (name: string, text: string, thread?: string, title?: string) =>
    request<BotSendResult>("POST", `${bot(name)}/messages`, { text, thread: thread || undefined, title: title || undefined }),
  threads: (name: string, all = false) =>
    request<{ threads: BotThread[] | null }>("GET", `${bot(name)}/threads` + query({ all: all ? "true" : undefined })).then((r) => r.threads ?? []),
  thread: (name: string, thread: string) =>
    request<BotThreadDetail>("GET", `${bot(name)}/threads/${encodeURIComponent(thread)}`).then((t) => ({ ...t, messages: t.messages ?? [] })),
  closeThread: (name: string, thread: string) => request<BotThread>("POST", `${bot(name)}/threads/${encodeURIComponent(thread)}/close`),
  deliveries: (name: string, q: DeliveryQuery = {}) =>
    request<{ deliveries: BotDelivery[] | null }>("GET", `${bot(name)}/deliveries` + deliveryQuery(q)).then((r) => r.deliveries ?? []),
  cancel: (name: string, id: string) => request<BotDelivery>("POST", `${bot(name)}/deliveries/${encodeURIComponent(id)}/cancel`),
  retry: (name: string, id: string) => request<BotSendResult>("POST", `${bot(name)}/deliveries/${encodeURIComponent(id)}/retry`),
  // A bot's computer (ADR 0053): its state, its tabs and browser log, and
  // the takeover of its screen by a person (ADR 0056).
  computer: (name: string) => request<BotComputer>("GET", `${bot(name)}/computer`),
  stopComputer: (name: string) => request<void>("POST", `${bot(name)}/computer/stop`),
  resetComputer: (name: string) => request<void>("POST", `${bot(name)}/computer/reset`),
  tabs: (name: string) => request<{ tabs: BotTab[] | null }>("GET", `${bot(name)}/computer/tabs`).then((r) => r.tabs ?? []),
  // browserLog returns the last lines, oldest first.
  browserLog: (name: string, q: { limit?: number; thread?: string } = {}) =>
    request<{ lines: BrowserLogLine[] | null }>("GET", `${bot(name)}/computer/log` + query({ limit: q.limit, thread: q.thread })).then(
      (r) => r.lines ?? [],
    ),
  // takeover is the open takeover, a person's lease or the bot's request
  // for one; undefined when there is none.
  takeover: (name: string) =>
    request<{ takeover: Takeover | null }>("GET", `${bot(name)}/computer/takeover`).then((r) => r.takeover ?? undefined),
  // takeControl gives viewer connection viewer the lease: the bot's
  // request, or a takeover of the caller's own.
  takeControl: (name: string, viewer: string) => request<Takeover>("POST", `${bot(name)}/computer/takeover`, { viewer }),
  // handBack returns the computer: a bot that asked continues.
  handBack: (name: string) => request<Takeover>("POST", `${bot(name)}/computer/takeover/return`),
  // cancelTakeover ends the takeover and cancels the delivery that asked.
  cancelTakeover: (name: string) => request<Takeover>("POST", `${bot(name)}/computer/takeover/cancel`),

  // allDeliveries lists every bot's deliveries, each with its bot's name.
  allDeliveries: (q: DeliveryQuery = {}) =>
    request<{ deliveries: BotDelivery[] | null }>("GET", "/api/v1/bot-deliveries" + deliveryQuery({ ...q, thread: undefined })).then(
      (r) => r.deliveries ?? [],
    ),
};

// A delivery on its way: the page polls while one is.
const pending = ["queued", "starting", "running", "waiting"];
export const deliveryPending = (status?: string) => !!status && pending.includes(status);

// Only a queued, starting or running delivery is cancelled; a waiting one
// waits for a person to answer its bot's handoff, and ends with it.
export const canCancel = (status: string) => ["queued", "starting", "running"].includes(status);

// takeoverOpen reports whether a takeover still waits for or has a person.
export const takeoverOpen = (t?: Takeover): t is Takeover => !!t && t.status !== "ended";

// handoffOf returns the open takeover a delivery asked for with
// browser_handoff, or undefined.
export const handoffOf = (t: Takeover | undefined, delivery: string) => (takeoverOpen(t) && t.delivery === delivery ? t : undefined);

// deliveryNote is how a delivery's status reads beside it: a delivery
// parked by its bot's handoff waits for a person.
export const deliveryNote = (d: Pick<BotDelivery, "status" | "error">) =>
  d.status === "waiting" && d.error === "handoff" ? "waiting for a person to take over the browser" : d.error;

// tabThread returns the thread that drives tab, from the computer's tabs.
export const tabThread = (tabs: BotTab[] | undefined, tab?: string) => (tab ? tabs?.find((t) => t.tab === tab)?.thread : undefined);

// toolLabel is a browser log line's tool as people read it: without the
// browser_ prefix, with its step in a browser_steps batch.
export const toolLabel = (l: Pick<BrowserLogLine, "tool" | "step">) =>
  l.tool.replace(/^browser_/, "") + (l.step ? ` (step ${l.step})` : "");

// logTarget is what a browser log line acted on, with the text typed into
// a field that is not secret.
export const logTarget = (l: Pick<BrowserLogLine, "target" | "text">) =>
  [l.target, l.text ? JSON.stringify(l.text) : ""].filter(Boolean).join(" ");

export const canRetry = (status: string) => ["failed", "interrupted", "cancelled"].includes(status);

// threadPending reports whether any message of a thread is still on its
// way, so the page knows to poll it.
export const threadPending = (t?: BotThreadDetail) => !!t && t.messages.some((m) => deliveryPending(m.delivery?.status));

export const botLabel = (b: Pick<Bot, "name" | "display_name">) => b.display_name || b.name;

export const threadLabel = (t: Pick<BotThread, "kind" | "title" | "key">) =>
  t.kind === "main" ? "Main thread" : t.title || (t.key ? `Thread ${t.key}` : "Untitled thread");

export interface Origin {
  kind: string;
  ref: string;
  // trusted: the text speaks for a person; any other is data to the bot.
  trusted: boolean;
}

export function parseOrigin(origin: string): Origin {
  const i = origin.indexOf(":");
  const kind = i < 0 ? origin : origin.slice(0, i);
  return { kind, ref: i < 0 ? "" : origin.slice(i + 1), trusted: kind === "person" };
}

// author names who wrote a message: the bot for its replies, else its
// origin, a person by name.
export function author(m: Pick<BotMessage, "role" | "origin" | "actor">, botName: string): string {
  if (m.role === "reply") return botName;
  const o = parseOrigin(m.origin);
  switch (o.kind) {
    case "person":
      return displayActor(m.actor ?? "");
    case "bot":
      return `Bot ${m.actor || o.ref}`;
    case "workflow":
      return `Workflow ${o.ref || m.actor || ""}`.trim();
    default:
      return m.origin || "Unknown";
  }
}

// displayActor shows a principal as a person reads it: a token's name,
// or "A person" when the daemon could not name one (the loopback UI).
export function displayActor(actor: string): string {
  const name = actor.replace(/^token:/, "");
  return name && name !== "unknown" ? name : "A person";
}

// firstLine is a message's first line, cut to n characters, for a list.
export function firstLine(text: string, n = 80): string {
  const line = text.trimStart().split("\n", 1)[0].trim();
  return line.length > n ? line.slice(0, n - 1) + "…" : line;
}
