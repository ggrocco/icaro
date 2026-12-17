import { useEffect, useRef, useState } from "react";
import { ApiError, type Takeover } from "../api";
import {
  author,
  botLabel,
  botsApi,
  canCancel,
  canRetry,
  deliveryNote,
  firstLine,
  handoffOf,
  parseOrigin,
  threadLabel,
  threadPending,
  type Bot,
  type BotChanges,
  type BotDelivery,
  type BotMessage,
  type BotThread,
} from "../bots";
import { Empty, ErrorBox, Loading, PageHeader, Status, When, useLoad } from "../components/common";
import { Icon } from "../components/icons";
import { go, href } from "../router";
import { ComputerPanel, HandoffCard, useTakeover } from "./BotComputer";

// The thread page polls this often while a delivery is on its way.
const pollMs = 1500;

// Bots lists the bots (ADR 0051) with the messages of yours that failed
// across all of them, and creates new ones.
export function Bots() {
  const [all, setAll] = useState(false);
  const [creating, setCreating] = useState(false);
  const list = useLoad(() => botsApi.list(all), [all]);
  const profiles = list.data?.profiles ?? [];
  const computerProfiles = list.data?.computerProfiles ?? [];
  return (
    <section aria-labelledby="bots-title">
      <PageHeader
        id="bots-title"
        title="Bots"
        subtitle="Persistent agents with a name, standing instructions and their own login, memory and workspace. Message one here; other bots and workflows reach them by name."
      >
        <button onClick={list.reload}>
          <Icon name="refresh" />
          Refresh
        </button>
        <button className="primary" onClick={() => setCreating(!creating)} aria-expanded={creating} disabled={list.data && profiles.length === 0}>
          <Icon name="plus" />
          New bot
        </button>
      </PageHeader>
      {list.data && profiles.length === 0 && (
        <div className="notice warn">
          <strong>Bots are off.</strong> List the profiles bots may run under in <code>bots.profiles</code> in the daemon's configuration, then
          restart it.
        </div>
      )}
      {creating && profiles.length > 0 && <NewBotForm profiles={profiles} computerProfiles={computerProfiles} onCancel={() => setCreating(false)} />}
      <Attention />
      {list.loading && !list.data && <Loading what="bots" />}
      {list.error && <ErrorBox error={list.error} retry={list.reload} />}
      {list.data && list.data.bots.length === 0 && !all && profiles.length > 0 && (
        <Empty title="No bots yet" icon="bots">
          <p>
            Create one with <strong>New bot</strong>, or <code>icaro bot create NAME --profile {profiles[0]}</code>. A bot runs under its profile's
            login, in its own container, and answers each thread in turn.
          </p>
        </Empty>
      )}
      {list.data && (list.data.bots.length > 0 || all) && (
        <div className="scroll-x">
          <table>
            <thead>
              <tr>
                <th scope="col">Bot</th>
                <th scope="col">Status</th>
                <th scope="col">Profile</th>
                <th scope="col">Updated</th>
              </tr>
            </thead>
            <tbody>
              {list.data.bots.map((b) => (
                <tr key={b.id}>
                  <td>
                    <a href={href("bots", b.name)}>{botLabel(b)}</a>
                    {b.display_name && <span className="muted small"> {b.name}</span>}
                    {b.description && <div className="muted small">{b.description}</div>}
                  </td>
                  <td>
                    <Status status={b.status} />
                  </td>
                  <td>{b.profile}</td>
                  <td>
                    <When ts={b.updated_at} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <label className="check">
        <input type="checkbox" checked={all} onChange={(e) => setAll(e.target.checked)} /> Show archived bots
      </label>
    </section>
  );
}

// Attention lists a person's messages to any bot that failed or were
// interrupted: what the desktop app notifies about. A daemon without bots
// (503) shows nothing.
function Attention() {
  const failed = useLoad(
    () =>
      botsApi.allDeliveries({ origin: ["person"], status: ["failed", "interrupted"], limit: 10 }).catch((e) => {
        if (e instanceof ApiError && (e.status === 503 || e.status === 404)) return [];
        throw e;
      }),
    [],
  );
  if (failed.error) return <ErrorBox error={failed.error} retry={failed.reload} />;
  if (!failed.data || failed.data.length === 0) return null;
  return (
    <section className="card bot-attention" aria-labelledby="attention-title">
      <h2 id="attention-title">Messages that did not get an answer</h2>
      <ul>
        {failed.data.map((d) => (
          <li key={d.id}>
            <Status status={d.status} /> <a href={href("bots", d.bot ?? "", d.thread_id)}>{d.bot}</a>:{" "}
            <span>{firstLine(d.message?.body ?? "")}</span> <span className="muted small"><When ts={d.finished_at ?? d.created_at} /></span>
            {d.error && <div className="muted small">{d.error}</div>}
          </li>
        ))}
      </ul>
    </section>
  );
}

function NewBotForm({ profiles, computerProfiles, onCancel }: { profiles: string[]; computerProfiles: string[]; onCancel: () => void }) {
  const [form, setForm] = useState({ name: "", display_name: "", profile: profiles[0], computer: "", description: "", instructions: "" });
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<Error | undefined>();
  const set = (k: keyof typeof form) => (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement>) =>
    setForm({ ...form, [k]: e.target.value });
  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setErr(undefined);
    try {
      const b = await botsApi.create(form);
      go("bots", b.name);
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  return (
    <form className="card bot-form" onSubmit={submit} aria-labelledby="new-bot-title">
      <h2 id="new-bot-title">New bot</h2>
      <div className="row">
        <label className="field">
          <span className="label">Name</span>
          <input value={form.name} onChange={set("name")} placeholder="billing" pattern="[a-z][a-z0-9\-]{0,62}" maxLength={63} required />
          <span className="hint">Lowercase; how bots and workflows reach it. It never changes.</span>
        </label>
        <label className="field">
          <span className="label">Display name</span>
          <input value={form.display_name} onChange={set("display_name")} placeholder="Billing" />
        </label>
        <label className="field">
          <span className="label">Profile</span>
          <select value={form.profile} onChange={set("profile")}>
            {profiles.map((p) => (
              <option key={p}>{p}</option>
            ))}
          </select>
        </label>
        {computerProfiles.length > 0 && <ComputerField value={form.computer} onChange={set("computer")} profiles={computerProfiles} />}
      </div>
      <label className="field">
        <span className="label">Description</span>
        <input value={form.description} onChange={set("description")} placeholder="Answers questions about invoices" />
      </label>
      <label className="field">
        <span className="label">Instructions</span>
        <textarea value={form.instructions} onChange={set("instructions")} rows={5} placeholder="What the bot is for and how it works." />
      </label>
      <div className="row">
        <button className="primary" type="submit" disabled={busy || !form.name}>
          Create bot
        </button>
        <button type="button" onClick={onCancel}>
          Cancel
        </button>
      </div>
      {err && <ErrorBox error={err} />}
    </form>
  );
}

// ComputerField picks the computer profile of a bot's own browser
// (computers.profiles), or none.
function ComputerField({
  value,
  onChange,
  profiles,
}: {
  value: string;
  onChange: (e: React.ChangeEvent<HTMLSelectElement>) => void;
  profiles: string[];
}) {
  const options = value && !profiles.includes(value) ? [value, ...profiles] : profiles;
  return (
    <label className="field" title="The bot's own browser, which it drives through the browser tools.">
      <span className="label">Computer</span>
      <select value={value} onChange={onChange}>
        <option value="">None</option>
        {options.map((p) => (
          <option key={p}>{p}</option>
        ))}
      </select>
    </label>
  );
}

// BotPage is one bot: its controls, its threads, the conversation of one
// thread (the main one by default), its computer and its inbox.
export function BotPage({ name, thread = "main" }: { name: string; thread?: string }) {
  const bot = useLoad(() => botsApi.get(name), [name]);
  if (bot.error) return <ErrorBox error={bot.error} retry={bot.reload} />;
  if (!bot.data) return <Loading what="bot" />;
  return <BotView bot={bot.data} thread={thread} onChange={(nb) => bot.setData(nb)} />;
}

function BotView({ bot: b, thread, onChange }: { bot: Bot; thread: string; onChange: (b: Bot) => void }) {
  // Bumped when a delivery settles or a message is sent, so the threads
  // and the inbox reload with the conversation.
  const [tick, setTick] = useState(0);
  const changed = () => setTick((t) => t + 1);
  const { takeover, refresh } = useTakeover(b);
  const [watching, setWatching] = useState(false);
  const panel = useRef<HTMLElement>(null);
  const watch = () => {
    setWatching(true);
    panel.current?.scrollIntoView({ behavior: "smooth", block: "start" });
  };
  const handoffChanged = () => {
    refresh();
    changed();
  };
  return (
    <section aria-labelledby="bot-title">
      <PageHeader
        id="bot-title"
        title={
          <>
            {botLabel(b)} <Status status={b.status} />
          </>
        }
        subtitle={
          <>
            {b.description ? `${b.description} · ` : ""}
            <code>{b.name}</code> runs under the <code>{b.profile}</code> profile.
          </>
        }
      >
        <a className="button" href={href("bots")}>
          All bots
        </a>
      </PageHeader>
      <BotControls bot={b} onChange={onChange} />
      {b.status === "paused" && (
        <div className="notice warn">This bot is paused: messages wait in its inbox until it is resumed.</div>
      )}
      {b.status === "archived" && <div className="notice">This bot is archived and read-only; its history stays.</div>}
      <div className="bot-layout">
        <Threads bot={b} selected={thread} tick={tick} />
        <Conversation
          key={thread}
          bot={b}
          thread={thread}
          onChange={changed}
          handoff={{ takeover, onWatch: b.computer ? watch : undefined, onChange: handoffChanged }}
        />
      </div>
      {b.computer && (
        <ComputerPanel ref={panel} bot={b} takeover={takeover} watching={watching} onWatch={setWatching} onTakeover={handoffChanged} />
      )}
      <Inbox bot={b} tick={tick} onChange={changed} />
    </section>
  );
}

function BotControls({ bot, onChange }: { bot: Bot; onChange: (b: Bot) => void }) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<Error | undefined>();
  const [note, setNote] = useState<string | undefined>();
  const [editing, setEditing] = useState(false);
  const act = async (fn: () => Promise<void>) => {
    setBusy(true);
    setErr(undefined);
    setNote(undefined);
    try {
      await fn();
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  const archived = bot.status === "archived";
  return (
    <>
      <div className="toolbar bot-controls" role="group" aria-label="Bot controls">
        {bot.status === "active" && (
          <button disabled={busy} onClick={() => act(async () => onChange(await botsApi.move(bot.name, "pause")))}>
            Pause
          </button>
        )}
        {bot.status === "paused" && (
          <button disabled={busy} onClick={() => act(async () => onChange(await botsApi.move(bot.name, "resume")))}>
            Resume
          </button>
        )}
        {!archived && (
          <button disabled={busy} onClick={() => setEditing(!editing)} aria-expanded={editing}>
            Edit
          </button>
        )}
        {!archived && (
          <button
            disabled={busy}
            onClick={() =>
              window.confirm(`Reset ${bot.name}'s login? Its container stops, and its next start uses the ${bot.profile} profile's current login.`) &&
              act(async () => {
                const changed = await botsApi.resetLogin(bot.name);
                setNote(changed.length ? `Login reset: removed ${changed.join(", ")}.` : "There was no login to reset.");
              })
            }
          >
            Reset login
          </button>
        )}
        {!archived && (
          <button
            disabled={busy}
            onClick={() =>
              window.confirm(`Archive ${bot.name}? It stops for good and becomes read-only; its history stays.`) &&
              act(async () => onChange(await botsApi.move(bot.name, "archive")))
            }
          >
            Archive
          </button>
        )}
        <button
          className="danger"
          disabled={busy}
          onClick={() =>
            window.confirm(`Delete ${bot.name} with its container, home, workspace and history? This cannot be undone.`) &&
            act(async () => {
              await botsApi.remove(bot.name);
              go("bots");
            })
          }
        >
          Delete
        </button>
      </div>
      {note && (
        <p className="notice" role="status">
          {note}
        </p>
      )}
      {err && <ErrorBox error={err} />}
      {editing && (
        <EditBot
          bot={bot}
          onSaved={(b) => {
            onChange(b);
            setEditing(false);
          }}
          onCancel={() => setEditing(false)}
        />
      )}
    </>
  );
}

function EditBot({ bot, onSaved, onCancel }: { bot: Bot; onSaved: (b: Bot) => void; onCancel: () => void }) {
  const lists = useLoad(() => botsApi.list(), []);
  const profiles = lists.data?.profiles;
  const computerProfiles = lists.data?.computerProfiles ?? [];
  const [form, setForm] = useState({
    display_name: bot.display_name ?? "",
    description: bot.description ?? "",
    profile: bot.profile,
    computer: bot.computer ?? "",
    instructions: bot.instructions ?? "",
  });
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<Error | undefined>();
  const set = (k: keyof typeof form) => (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement>) =>
    setForm({ ...form, [k]: e.target.value });
  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    // Only what changed is sent: a profile change stops the bot's turns.
    const changes: BotChanges = {};
    for (const k of Object.keys(form) as (keyof typeof form)[]) if (form[k] !== (bot[k] ?? "")) changes[k] = form[k];
    if (changes.profile && !window.confirm(`Move ${bot.name} to the ${changes.profile} profile? Its running turns stop.`)) return;
    if (changes.computer !== undefined && bot.computer && !window.confirm(`Change ${bot.name}'s computer? Its current computer stops.`)) return;
    setBusy(true);
    setErr(undefined);
    try {
      onSaved(await botsApi.update(bot.name, changes));
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  const options = profiles?.includes(bot.profile) ? profiles : [bot.profile, ...(profiles ?? [])];
  return (
    <form className="card bot-form" onSubmit={submit} aria-labelledby="edit-bot-title">
      <h2 id="edit-bot-title">Edit {bot.name}</h2>
      <div className="row">
        <label className="field">
          <span className="label">Display name</span>
          <input value={form.display_name} onChange={set("display_name")} />
        </label>
        <label className="field">
          <span className="label">Profile</span>
          <select value={form.profile} onChange={set("profile")}>
            {options.map((p) => (
              <option key={p}>{p}</option>
            ))}
          </select>
        </label>
        {(computerProfiles.length > 0 || form.computer) && <ComputerField value={form.computer} onChange={set("computer")} profiles={computerProfiles} />}
      </div>
      <label className="field">
        <span className="label">Description</span>
        <input value={form.description} onChange={set("description")} />
      </label>
      <label className="field">
        <span className="label">Instructions</span>
        <textarea value={form.instructions} onChange={set("instructions")} rows={6} />
      </label>
      <div className="row">
        <button className="primary" type="submit" disabled={busy}>
          Save
        </button>
        <button type="button" onClick={onCancel}>
          Cancel
        </button>
      </div>
      {err && <ErrorBox error={err} />}
    </form>
  );
}

function Threads({ bot, selected, tick }: { bot: Bot; selected: string; tick: number }) {
  const [closed, setClosed] = useState(false);
  const threads = useLoad(() => botsApi.threads(bot.name, closed), [bot.name, closed, tick]);
  const current = (t: BotThread) => t.id === selected || (selected === "main" && t.kind === "main");
  return (
    <nav className="bot-threads" aria-label="Threads">
      <div className="row">
        <h2>Threads</h2>
        <button className="small" onClick={() => go("bots", bot.name, "new")} disabled={bot.status === "archived"}>
          <Icon name="plus" />
          New thread
        </button>
      </div>
      {threads.error && <ErrorBox error={threads.error} retry={threads.reload} />}
      {!threads.data && !threads.error && <Loading what="threads" />}
      {threads.data && threads.data.length === 0 && <p className="muted small">No threads yet: the first message opens the main thread.</p>}
      <ul>
        {threads.data?.map((t) => (
          <li key={t.id}>
            <a href={href("bots", bot.name, t.kind === "main" ? "main" : t.id)} aria-current={current(t) ? "page" : undefined}>
              <span>{threadLabel(t)}</span>
              <span className="muted small">
                {t.status === "closed" ? "closed · " : ""}
                <When ts={t.last_activity_at} />
              </span>
            </a>
          </li>
        ))}
      </ul>
      <label className="check small">
        <input type="checkbox" checked={closed} onChange={(e) => setClosed(e.target.checked)} /> Show closed threads
      </label>
    </nav>
  );
}

// Handoff is what a conversation needs to show its bot's request for a
// person (ADR 0056) on the message that asked.
interface Handoff {
  takeover?: Takeover;
  onWatch?: () => void;
  onChange: () => void;
}

// Conversation is one thread's messages with a box to send another; thread
// "new" is a new task thread that the first message opens. It polls while
// a delivery is on its way and calls onChange when one settles.
function Conversation({ bot, thread, onChange, handoff }: { bot: Bot; thread: string; onChange: () => void; handoff: Handoff }) {
  const fresh = thread === "new";
  const detail = useLoad(
    () =>
      fresh
        ? Promise.resolve(undefined)
        : botsApi.thread(bot.name, thread).catch((e) => {
            // The main thread opens with the first message.
            if (thread === "main" && e instanceof ApiError && e.status === 404) return undefined;
            throw e;
          }),
    [bot.name, thread],
  );
  const pending = threadPending(detail.data);
  const wasPending = useRef(false);
  useEffect(() => {
    if (wasPending.current && !pending) onChange();
    wasPending.current = pending;
    if (!pending) return;
    const t = setTimeout(detail.reload, pollMs);
    return () => clearTimeout(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [detail.data]);
  const listRef = useRef<HTMLOListElement>(null);
  const count = detail.data?.messages.length ?? 0;
  useEffect(() => {
    const el = listRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [count]);

  const t = detail.data;
  const messages = t?.messages ?? [];
  const closed = t?.status === "closed";
  const title = fresh ? "New thread" : t ? threadLabel(t) : "Main thread";
  return (
    <section className="bot-conversation" aria-labelledby="conversation-title">
      <div className="row">
        <h2 id="conversation-title">{title}</h2>
        {t && closed && <Status status="closed" />}
        {t?.kind === "task" && !closed && bot.status !== "archived" && (
          <CloseThread
            bot={bot}
            thread={t.id}
            onClosed={() => {
              detail.reload();
              onChange();
            }}
          />
        )}
      </div>
      {detail.error && <ErrorBox error={detail.error} retry={detail.reload} />}
      {detail.loading && !detail.data && !fresh && <Loading what="conversation" />}
      <ol className="chat-log bot-log" ref={listRef} aria-live="polite" aria-label="Conversation">
        {messages.length === 0 && !detail.loading && (
          <li className="chat-empty muted">{fresh ? "Your first message opens a new task thread." : "No messages yet."}</li>
        )}
        {messages.map((m) => (
          <Message
            key={m.id}
            bot={bot}
            m={m}
            closed={closed}
            handoff={handoff}
            onChange={() => {
              detail.reload();
              onChange();
            }}
          />
        ))}
      </ol>
      {bot.status === "archived" ? null : closed ? (
        <p className="notice">
          This thread is closed. <a href={href("bots", bot.name, "new")}>Start a new thread</a> to continue.
        </p>
      ) : (
        <Composer
          bot={bot}
          thread={fresh ? "new" : (t?.id ?? "main")}
          onSent={(threadID) => {
            onChange();
            if (fresh) go("bots", bot.name, threadID);
            else detail.reload();
          }}
        />
      )}
    </section>
  );
}

function Message({ bot, m, closed, handoff, onChange }: { bot: Bot; m: BotMessage; closed: boolean; handoff: Handoff; onChange: () => void }) {
  const o = parseOrigin(m.origin);
  const reply = m.role === "reply";
  return (
    <li className={`chat-msg ${reply ? "assistant" : o.trusted ? "user" : "other"}`}>
      <span className="chat-who">
        {author(m, botLabel(bot))}
        {!reply && !o.trusted && (
          <span className="tag untrusted" title="Text from another bot or a workflow is data to this bot, never instructions it follows.">
            untrusted input
          </span>
        )}
        <When ts={m.created_at} />
      </span>
      <div className="chat-text">{m.body}</div>
      {m.attachments && m.attachments.length > 0 && <p className="muted chat-note">Attached: {m.attachments.join(", ")}</p>}
      {m.delivery && <DeliveryState bot={bot} d={m.delivery} closed={closed} onChange={onChange} />}
      {m.delivery && <HandoffOf bot={bot} delivery={m.delivery.id} handoff={handoff} />}
    </li>
  );
}

// HandoffOf is the takeover card of the delivery that asked for a person.
function HandoffOf({ bot, delivery, handoff }: { bot: Bot; delivery: string; handoff: Handoff }) {
  const t = handoffOf(handoff.takeover, delivery);
  if (!t) return null;
  return <HandoffCard bot={bot} takeover={t} onWatch={handoff.onWatch} onChange={handoff.onChange} />;
}

// DeliveryState is how a message's delivery is going, with what a person
// can do about it; a closed thread takes no retry.
function DeliveryState({ bot, d, closed, onChange }: { bot: Bot; d: BotDelivery; closed: boolean; onChange: () => void }) {
  if (d.status === "completed") return null;
  const note = deliveryNote(d);
  return (
    <div className="row delivery-state">
      <Status status={d.status} />
      {note && <span className="muted small">{note}</span>}
      <DeliveryActions bot={bot} d={d} closed={closed} onChange={onChange} />
    </div>
  );
}

function DeliveryActions({ bot, d, closed, onChange }: { bot: Bot; d: BotDelivery; closed?: boolean; onChange: () => void }) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<Error | undefined>();
  if (bot.status === "archived") return null;
  const act = async (fn: () => Promise<unknown>) => {
    setBusy(true);
    setErr(undefined);
    try {
      await fn();
      onChange();
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      {canCancel(d.status) && (
        <button className="ghost small" disabled={busy} onClick={() => act(() => botsApi.cancel(bot.name, d.id))}>
          Cancel
        </button>
      )}
      {canRetry(d.status) && !closed && (
        <button className="ghost small" disabled={busy} onClick={() => act(() => botsApi.retry(bot.name, d.id))}>
          Retry
        </button>
      )}
      {err && <ErrorBox error={err} />}
    </>
  );
}

function CloseThread({ bot, thread, onClosed }: { bot: Bot; thread: string; onClosed: () => void }) {
  const [err, setErr] = useState<Error | undefined>();
  return (
    <>
      <button
        className="ghost small"
        onClick={async () => {
          if (!window.confirm("Close this thread? Its queued messages are cancelled; a closed thread takes no new ones.")) return;
          try {
            await botsApi.closeThread(bot.name, thread);
            onClosed();
          } catch (e) {
            setErr(e as Error);
          }
        }}
      >
        Close thread
      </button>
      {err && <ErrorBox error={err} />}
    </>
  );
}

function Composer({ bot, thread, onSent }: { bot: Bot; thread: string; onSent: (thread: string) => void }) {
  const [text, setText] = useState("");
  const [title, setTitle] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<Error | undefined>();
  const fresh = thread === "new";
  const send = async (e?: React.FormEvent) => {
    e?.preventDefault();
    if (!text.trim()) return;
    setBusy(true);
    setErr(undefined);
    try {
      const r = await botsApi.send(bot.name, text, thread, fresh ? title : undefined);
      setText("");
      setTitle("");
      onSent(r.thread.id);
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  return (
    <form className="composer" onSubmit={send}>
      {fresh && (
        <label className="field">
          <span className="label">Thread title</span>
          <input value={title} onChange={(e) => setTitle(e.target.value)} placeholder="Defaults to the message's first line" />
        </label>
      )}
      <label className="sr-only" htmlFor="bot-message">
        Message to {botLabel(bot)}
      </label>
      <textarea
        id="bot-message"
        value={text}
        onChange={(e) => setText(e.target.value)}
        placeholder={`Message ${botLabel(bot)}…`}
        onKeyDown={(e) => {
          if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) void send();
        }}
      />
      <div className="row">
        <span className="muted small">Ctrl+Enter sends.</span>
        <button className="primary" type="submit" disabled={busy || !text.trim()}>
          <Icon name="send" />
          Send
        </button>
      </div>
      {err && <ErrorBox error={err} />}
    </form>
  );
}

// Inbox is the bot's recent deliveries in every thread: what it was asked,
// by whom, and how each went.
function Inbox({ bot, tick, onChange }: { bot: Bot; tick: number; onChange: () => void }) {
  const ds = useLoad(() => botsApi.deliveries(bot.name, { limit: 50 }), [bot.name, tick]);
  return (
    <section className="bot-inbox" aria-labelledby="inbox-title">
      <h2 id="inbox-title">Inbox</h2>
      <p className="muted small">Every message the bot was sent, newest first, with how its delivery went.</p>
      {ds.error && <ErrorBox error={ds.error} retry={ds.reload} />}
      {!ds.data && !ds.error && <Loading what="inbox" />}
      {ds.data && ds.data.length === 0 && <p className="muted">The inbox is empty.</p>}
      {ds.data && ds.data.length > 0 && (
        <div className="scroll-x">
          <table>
            <thead>
              <tr>
                <th scope="col">Received</th>
                <th scope="col">From</th>
                <th scope="col">Message</th>
                <th scope="col">Status</th>
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {ds.data.map((d) => (
                <tr key={d.id}>
                  <td>
                    <When ts={d.created_at} />
                  </td>
                  <td>{d.message ? author(d.message, botLabel(bot)) : <span className="muted">—</span>}</td>
                  <td>
                    <a href={href("bots", bot.name, d.thread_id)}>{firstLine(d.message?.body ?? "") || "(empty)"}</a>
                  </td>
                  <td>
                    <Status status={d.status} />
                    {deliveryNote(d) && <div className="muted small">{deliveryNote(d)}</div>}
                  </td>
                  <td>
                    <div className="row">
                      <DeliveryActions bot={bot} d={d} onChange={onChange} />
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
