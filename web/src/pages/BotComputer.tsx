import { forwardRef, useEffect, useState } from "react";
import { botDesktopURL, type Takeover } from "../api";
import {
  botLabel,
  botsApi,
  displayActor,
  logTarget,
  tabThread,
  takeoverOpen,
  toolLabel,
  type Bot,
  type BotTab,
  type BrowserLogLine,
} from "../bots";
import { ErrorBox, Loading, Status, When, useLoad } from "../components/common";
import { Icon } from "../components/icons";
import { DesktopViewer } from "../components/lazy";
import { href } from "../router";

// The page polls a bot's computer and takeover this often: a bot's
// request for a person should show without a reload.
const pollMs = 4000;

// How many of the browser log's last lines the panel shows.
const logLines = 50;

// useTakeover polls a bot's open takeover (ADR 0056): its request for a
// person, or a person's lease. A bot without a computer has none.
export function useTakeover(bot: Bot) {
  const [takeover, setTakeover] = useState<Takeover>();
  const [tick, setTick] = useState(0);
  useEffect(() => {
    if (!bot.computer) {
      setTakeover(undefined);
      return;
    }
    let live = true;
    const load = () =>
      botsApi
        .takeover(bot.name)
        .then((t) => live && setTakeover(t))
        // The panel reports what is wrong with the computer.
        .catch(() => undefined);
    void load();
    const t = setInterval(load, pollMs);
    return () => {
      live = false;
      clearInterval(t);
    };
  }, [bot.name, bot.computer, tick]);
  return { takeover, refresh: () => setTick((t) => t + 1) };
}

// HandoffCard is a bot's request for a person to take over its browser
// (browser_handoff), or a person's lease on it: in the bot's conversation
// and in its computer panel. The bot waits, like an approval, until a
// person hands the computer back or cancels the request.
export function HandoffCard({
  bot,
  takeover: t,
  onWatch,
  onChange,
}: {
  bot: Bot;
  takeover: Takeover;
  onWatch?: () => void;
  onChange: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<Error>();
  if (!takeoverOpen(t)) return null;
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
  const asked = !!t.delivery;
  const active = t.status === "active";
  return (
    <div className={"card handoff-card" + (active ? " active" : "")} role="group" aria-label="Takeover">
      <div className="row">
        <Icon name="desktop" />
        <strong>
          {active
            ? `${displayActor(t.actor ?? "")} has control of ${botLabel(bot)}'s browser`
            : `${botLabel(bot)} asks a person to take over its browser`}
        </strong>
        <span className="muted small">
          <When ts={t.started_at ?? t.created_at} />
        </span>
      </div>
      {t.message && <p className="handoff-message">{t.message}</p>}
      <p className="muted small">
        {active
          ? asked
            ? "Hand the computer back when you are done: the bot takes a fresh look and continues."
            : "The bot's browser tools wait while a person has control."
          : "Open the screen and take control, do what it asks, then hand the computer back. Cancelling ends the request it came from."}
        {t.tab && <> Tab {t.tab}.</>}
      </p>
      <div className="row">
        {onWatch && (
          <button className="small" onClick={onWatch}>
            <Icon name="desktop" />
            Show the screen
          </button>
        )}
        {active && (
          <button className="small primary" disabled={busy} onClick={() => act(() => botsApi.handBack(bot.name))}>
            Hand back
          </button>
        )}
        {(asked || active) && (
          <button
            className="small ghost"
            disabled={busy}
            onClick={() =>
              window.confirm(
                asked
                  ? `Cancel ${botLabel(bot)}'s request? The message that asked is cancelled.`
                  : `End the takeover of ${botLabel(bot)}'s computer?`,
              ) && act(() => botsApi.cancelTakeover(bot.name))
            }
          >
            {asked ? "Cancel request" : "End takeover"}
          </button>
        )}
      </div>
      {err && <ErrorBox error={err} />}
    </div>
  );
}

// ComputerPanel is a bot's computer (ADR 0053): its state, its screen on
// demand (opening it starts the computer), every thread's tabs and the
// browser log, the record of what the bot did on which site (ADR 0054).
export const ComputerPanel = forwardRef<
  HTMLElement,
  { bot: Bot; takeover?: Takeover; watching: boolean; onWatch: (w: boolean) => void; onTakeover: () => void }
>(function ComputerPanel({ bot, takeover, watching, onWatch, onTakeover }, ref) {
  const [tick, setTick] = useState(0);
  const comp = useLoad(() => botsApi.computer(bot.name), [bot.name, tick]);
  const tabs = useLoad(() => botsApi.tabs(bot.name), [bot.name, tick]);
  const log = useLoad(() => botsApi.browserLog(bot.name, { limit: logLines }), [bot.name, tick]);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<Error>();
  useEffect(() => {
    const t = setInterval(() => {
      if (document.visibilityState === "visible") setTick((n) => n + 1);
    }, pollMs);
    return () => clearInterval(t);
  }, []);
  const refresh = () => setTick((n) => n + 1);
  const act = async (fn: () => Promise<unknown>) => {
    setBusy(true);
    setErr(undefined);
    try {
      await fn();
      refresh();
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  const c = comp.data;
  const archived = bot.status === "archived";
  const thread = tabThread(tabs.data, takeover?.tab);
  return (
    <section className="computer-panel" aria-labelledby="computer-title" ref={ref}>
      <div className="row">
        <h2 id="computer-title">Computer</h2>
        {c && <Status status={c.status} />}
        <span className="muted small">
          <code>{bot.computer}</code> profile
          {c?.runtime && (
            <>
              {" "}
              · runtime <code>{c.runtime}</code>
            </>
          )}
          {c?.last_used_at && (
            <>
              {" "}
              · used <When ts={c.last_used_at} />
            </>
          )}
        </span>
      </div>
      <p className="muted small">
        {botLabel(bot)} drives its own browser here through the browser tools, never directly. It starts on first use and stops when idle; the
        sites it is signed in to stay until a reset. Opening its screen and taking control are recorded in the{" "}
        <a href={href("vault")}>vault audit</a>.
      </p>
      {comp.error && <ErrorBox error={comp.error} retry={comp.reload} />}
      {c?.error && (
        <div className="notice error">
          <strong>The last start failed.</strong> {c.error}
        </div>
      )}
      <div className="toolbar" role="group" aria-label="Computer controls">
        <button
          aria-expanded={watching}
          disabled={archived && !watching}
          onClick={() => onWatch(!watching)}
          title={watching ? undefined : "Opening the screen starts the computer if it is stopped. It is recorded in the vault audit."}
        >
          <Icon name="desktop" />
          {watching ? "Close the screen" : "Show the screen"}
        </button>
        <button disabled={busy || c?.status !== "running"} onClick={() => act(() => botsApi.stopComputer(bot.name))}>
          <Icon name="stop" />
          Stop
        </button>
        <button
          className="danger"
          disabled={busy || archived}
          onClick={() =>
            window.confirm(`Reset ${bot.name}'s computer? It stops, and its browser profile goes: every site it is signed in to. Its downloads stay.`) &&
            act(() => botsApi.resetComputer(bot.name))
          }
        >
          Reset
        </button>
      </div>
      {err && <ErrorBox error={err} />}
      {takeover && takeoverOpen(takeover) && (
        <>
          <HandoffCard bot={bot} takeover={takeover} onWatch={watching ? undefined : () => onWatch(true)} onChange={onTakeover} />
          {thread && (
            <p className="muted small">
              Asked from <a href={href("bots", bot.name, thread)}>its thread</a>.
            </p>
          )}
        </>
      )}
      {watching && (
        <DesktopViewer
          url={(v) => botDesktopURL(bot.name, v)}
          take={(v) => botsApi.takeControl(bot.name, v).finally(onTakeover)}
          release={() => botsApi.handBack(bot.name).finally(onTakeover)}
          releaseLabel="Hand back"
          label={`${botLabel(bot)}'s screen`}
          refused="The connection was refused or lost: the computer may have failed to start, or the daemon may run no computers."
          inControl="In control: your keyboard and mouse go to the bot's browser, and its browser tools wait. Hand it back when you are done; without input for a while, control is handed back."
          leaseOpen={takeover ? takeoverOpen(takeover) : false}
          onControl={() => refresh()}
        />
      )}
      <div className="computer-details">
        <Tabs tabs={tabs.data} error={tabs.error} reload={tabs.reload} bot={bot} handoffTab={takeover?.tab} />
        <BrowserLog lines={log.data} error={log.error} reload={log.reload} bot={bot} />
      </div>
    </section>
  );
});

function Tabs({ tabs, error, reload, bot, handoffTab }: { tabs?: BotTab[]; error?: Error; reload: () => void; bot: Bot; handoffTab?: string }) {
  return (
    <section aria-labelledby="tabs-title">
      <h3 id="tabs-title">Tabs</h3>
      {error && <ErrorBox error={error} retry={reload} />}
      {!tabs && !error && <Loading what="tabs" />}
      {tabs && tabs.length === 0 && <p className="muted small">No tabs: the bot has not opened a page.</p>}
      {tabs && tabs.length > 0 && (
        <ul className="computer-tabs">
          {tabs.map((t) => (
            <li key={t.tab} className={t.tab === handoffTab ? "handoff" : undefined}>
              <div className="row">
                <Status status={t.state} />
                <span className="tab-title">{t.title || t.origin || "Untitled"}</span>
              </div>
              <div className="muted small">
                {t.url && <span className="tab-url">{t.url}</span>}
                {t.thread && (
                  <>
                    {" "}
                    · <a href={href("bots", bot.name, t.thread)}>thread</a>
                  </>
                )}{" "}
                · <When ts={t.updated_at} />
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function BrowserLog({ lines, error, reload, bot }: { lines?: BrowserLogLine[]; error?: Error; reload: () => void; bot: Bot }) {
  const newest = lines ? [...lines].reverse() : undefined;
  return (
    <section aria-labelledby="browser-log-title">
      <h3 id="browser-log-title">Browser log</h3>
      <p className="muted small">What the bot did on which site, newest first. Secrets were redacted as it was written.</p>
      {error && <ErrorBox error={error} retry={reload} />}
      {!newest && !error && <Loading what="browser log" />}
      {newest && newest.length === 0 && <p className="muted small">The browser log is empty.</p>}
      {newest && newest.length > 0 && (
        <div className="scroll-x">
          <table className="browser-log">
            <thead>
              <tr>
                <th scope="col">When</th>
                <th scope="col">Tool</th>
                <th scope="col">Site</th>
                <th scope="col">Target</th>
                <th scope="col">Outcome</th>
              </tr>
            </thead>
            <tbody>
              {newest.map((l, i) => (
                <tr key={`${l.time}-${i}`}>
                  <td>
                    {l.thread ? (
                      <a href={href("bots", bot.name, l.thread)}>
                        <When ts={l.time} />
                      </a>
                    ) : (
                      <When ts={l.time} />
                    )}
                  </td>
                  <td>
                    <code>{toolLabel(l)}</code>
                  </td>
                  <td>{l.origin || <span className="muted">—</span>}</td>
                  <td>{logTarget(l) || <span className="muted">—</span>}</td>
                  <td className={l.outcome === "ok" ? "muted" : "log-error"}>{l.outcome}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
