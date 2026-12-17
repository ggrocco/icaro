import RFB from "@novnc/novnc";
import { useEffect, useRef, useState } from "react";
import { newViewerID } from "../api";
import { ErrorBox } from "./common";
import { Icon } from "./icons";

type State = "connecting" | "connected" | "disconnected";

export interface DesktopViewerProps {
  // url is the screen's WebSocket for viewer connection viewer.
  url: (viewer: string) => string;
  // take asks the daemon for the control lease for viewer; release ends it.
  take: (viewer: string) => Promise<unknown>;
  release: () => Promise<unknown>;
  // label names the screen for assistive technology.
  label: string;
  // refused explains a connection that was refused or lost.
  refused: string;
  // releaseLabel names the button that ends control ("Release control").
  releaseLabel?: string;
  // inControl explains what control means while this viewer has it.
  inControl: string;
  // leaseOpen, when known, is whether a lease is still open on the screen:
  // false ends this viewer's control, as when a person hands it back from
  // elsewhere.
  leaseOpen?: boolean;
  // onControl reports a change of control, after the daemon agreed.
  onControl?: (inControl: boolean) => void;
}

// DesktopViewer shows a computer's screen (ADR 0050, ADR 0056) over the
// daemon's authenticated WebSocket. It opens view-only; taking control asks
// the daemon for the screen's lease, held by this connection alone: only
// then does the daemon pass its keyboard and mouse on. Every open, close
// and lease is recorded in the vault audit.
export default function DesktopViewer(p: DesktopViewerProps) {
  const screen = useRef<HTMLDivElement>(null);
  const rfb = useRef<RFB | null>(null);
  const [state, setState] = useState<State>("connecting");
  const [reason, setReason] = useState<string>();
  const [control, setControl] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [viewer, setViewer] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Error>();
  const { url, refused, onControl } = p;

  const changeControl = (c: boolean) => {
    setControl(c);
    onControl?.(c);
  };

  useEffect(() => {
    if (!screen.current) return;
    setState("connecting");
    setReason(undefined);
    setControl(false);
    // Each connection draws its own id: the lease is bound to it.
    const v = newViewerID();
    setViewer(v);
    const r = new RFB(screen.current, url(v), { wsProtocols: ["binary"], shared: true });
    r.viewOnly = true;
    r.scaleViewport = true;
    r.background = "transparent";
    r.addEventListener("connect", () => setState("connected"));
    r.addEventListener("disconnect", (e) => {
      setState("disconnected");
      setControl(false); // the daemon let go of the lease with the connection
      onControl?.(false);
      const clean = (e as CustomEvent<{ clean: boolean }>).detail?.clean;
      setReason(clean ? "The screen closed." : refused);
    });
    rfb.current = r;
    return () => {
      rfb.current = null;
      r.disconnect();
    };
    // url and refused are fixed for a viewer; a new one is a new component.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [attempt]);

  useEffect(() => {
    if (rfb.current) {
      rfb.current.viewOnly = !control;
      if (control) rfb.current.focus();
    }
  }, [control, state]);

  // A lease that ended elsewhere ends this viewer's control.
  useEffect(() => {
    if (p.leaseOpen === false && control) changeControl(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [p.leaseOpen]);

  const toggle = async () => {
    setBusy(true);
    setError(undefined);
    try {
      if (control) {
        await p.release();
        changeControl(false);
      } else {
        await p.take(viewer);
        changeControl(true);
      }
    } catch (e) {
      setError(e instanceof Error ? e : new Error(String(e)));
      if (control) changeControl(false);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="desktop-viewer">
      <div className="toolbar" role="group" aria-label="Screen controls">
        <button aria-pressed={control} disabled={state !== "connected" || busy} onClick={toggle} className={control ? "primary" : undefined}>
          <Icon name="desktop" />
          {control ? (p.releaseLabel ?? "Release control") : "Take control"}
        </button>
        {state === "disconnected" && (
          <button onClick={() => setAttempt(attempt + 1)}>
            <Icon name="refresh" />
            Reconnect
          </button>
        )}
      </div>
      <p className="muted small" role="status">
        {state === "connecting" && "Connecting…"}
        {state === "connected" && (control ? p.inControl : "View only.")}
        {state === "disconnected" && reason}
      </p>
      {error && <ErrorBox error={error} />}
      <div ref={screen} className={"desktop-screen" + (control ? " in-control" : "")} aria-label={p.label} />
    </div>
  );
}
