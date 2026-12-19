import { useEffect, useState } from "react";
import { banner, DAEMON_LOG, loadDismissed, saveDismissed, subscribeUpdate, updateApi, waitingText, type UpdateStatus } from "../update";
import { href } from "../router";
import { ErrorBox } from "./common";
import { Icon } from "./icons";

// useUpdateStatus follows the daemon's update state; the stream sends the
// state first, then each change. loadedOn is the version the page first
// saw, which is the one its code came from.
export function useUpdateStatus() {
  const [status, setStatus] = useState<UpdateStatus | undefined>();
  const [loadedOn, setLoadedOn] = useState<string | undefined>();
  useEffect(
    () =>
      subscribeUpdate((s) => {
        setStatus(s);
        setLoadedOn((v) => v ?? s.current);
      }),
    [],
  );
  return { status, setStatus, loadedOn };
}

// UpdateBanner sits above every page: a newer release, an install waiting
// for a quiet moment, an install that was rolled back, or a daemon that
// now runs a newer version than this page.
export function UpdateBanner() {
  const { status, setStatus, loadedOn } = useUpdateStatus();
  const [dismissed, setDismissed] = useState(loadDismissed);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<Error | undefined>();
  const b = banner(status, loadedOn, dismissed);
  if (!b) return null;
  const act = (f: () => Promise<UpdateStatus>) => async () => {
    setBusy(true);
    setErr(undefined);
    try {
      setStatus(await f());
    } catch (e) {
      setErr(e as Error);
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="update-banner">
      {b.kind === "updated" && (
        <div className="notice" role="status">
          <strong>Ícaro {b.version} is running.</strong> Reload to use its web UI.
          <button className="ghost" onClick={() => window.location.reload()}>
            <Icon name="refresh" />
            Reload
          </button>
        </div>
      )}
      {b.kind === "rolled_back" && (
        <div className="notice warn" role="alert">
          <strong>
            Ícaro {b.version} did not start{b.from ? `; ${b.from} is back` : ""}.
          </strong>{" "}
          {b.error && <span>{b.error}. </span>}
          It is not offered again. The new daemon's startup is in <code>{DAEMON_LOG}</code>; see{" "}
          <a href={href("settings")}>Settings</a>.
          <button
            className="ghost"
            onClick={() => {
              const next = new Set(dismissed).add(b.key);
              saveDismissed(next);
              setDismissed(next);
            }}
          >
            Dismiss
          </button>
        </div>
      )}
      {b.kind === "pending" && (
        <div className="notice" role="status">
          <strong>Ícaro {b.version} is ready to install</strong>, {waitingText(b.waiting)}.
          <button className="ghost" disabled={busy} onClick={act(updateApi.install)}>
            Install now
          </button>
        </div>
      )}
      {b.kind === "available" && (
        <div className="notice" role="status">
          <strong>Ícaro {b.version} is available</strong> (you have {b.current}).{" "}
          {b.notes && (
            <a href={b.notes} target="_blank" rel="noreferrer">
              Release notes
            </a>
          )}
          {b.action.type === "install" && (
            <button className="ghost" disabled={busy} onClick={act(updateApi.install)}>
              Install now
            </button>
          )}
          {b.action.type === "command" && (
            <span>
              {" "}
              Update with <code>{b.action.command}</code>.
            </span>
          )}
          {b.action.type === "manual" && <span> Install it by hand: {b.action.reason}.</span>}
          <button className="ghost" disabled={busy} onClick={act(() => updateApi.skip(b.version))}>
            Skip this version
          </button>
        </div>
      )}
      {err && <ErrorBox error={err} />}
    </div>
  );
}
