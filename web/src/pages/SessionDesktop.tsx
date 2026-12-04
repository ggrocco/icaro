import RFB from "@novnc/novnc";
import { useEffect, useRef, useState } from "react";
import { desktopURL } from "../api";
import { PageHeader } from "../components/common";
import { Icon } from "../components/icons";
import { href } from "../router";

type State = "connecting" | "connected" | "disconnected";

// SessionDesktop shows a session's screen (ADR 0048): its browser and
// terminal, over the daemon's authenticated WebSocket. It opens view-only;
// taking control types into the agent's browser. Every open and close is
// recorded in the vault audit.
export default function SessionDesktop({ id }: { id: string }) {
  const screen = useRef<HTMLDivElement>(null);
  const rfb = useRef<RFB | null>(null);
  const [state, setState] = useState<State>("connecting");
  const [reason, setReason] = useState<string>();
  const [control, setControl] = useState(false);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    if (!screen.current) return;
    setState("connecting");
    setReason(undefined);
    const r = new RFB(screen.current, desktopURL(id), { wsProtocols: ["binary"], shared: true });
    r.viewOnly = true;
    r.scaleViewport = true;
    r.background = "transparent";
    r.addEventListener("connect", () => setState("connected"));
    r.addEventListener("disconnect", (e) => {
      setState("disconnected");
      const clean = (e as CustomEvent<{ clean: boolean }>).detail?.clean;
      setReason(clean ? "The desktop closed." : "The connection was refused or lost. Is the session running with a desktop?");
    });
    rfb.current = r;
    return () => {
      rfb.current = null;
      r.disconnect();
    };
  }, [id, attempt]);

  useEffect(() => {
    if (rfb.current) {
      rfb.current.viewOnly = !control;
      if (control) rfb.current.focus();
    }
  }, [control, state]);

  return (
    <section aria-labelledby="desktop-title" className="desktop-page">
      <PageHeader
        id="desktop-title"
        title="Session desktop"
        subtitle={`Session ${id}. You are watching the agent's screen; take control to type into its browser. Opening it is recorded in the vault audit.`}
      >
        <a className="button" href={href("vault")}>
          <Icon name="vault" />
          Audit
        </a>
        <button aria-pressed={control} disabled={state !== "connected"} onClick={() => setControl(!control)} className={control ? "primary" : undefined}>
          <Icon name="desktop" />
          {control ? "Release control" : "Take control"}
        </button>
        {state === "disconnected" && (
          <button onClick={() => setAttempt(attempt + 1)}>
            <Icon name="refresh" />
            Reconnect
          </button>
        )}
      </PageHeader>
      <p className="muted small" role="status">
        {state === "connecting" && "Connecting…"}
        {state === "connected" && (control ? "In control: your keyboard and mouse go to the session." : "View only.")}
        {state === "disconnected" && reason}
      </p>
      <div ref={screen} className={"desktop-screen" + (control ? " in-control" : "")} aria-label="Session screen" />
    </section>
  );
}
