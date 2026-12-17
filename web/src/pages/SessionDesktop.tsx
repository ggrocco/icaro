import { api, desktopURL } from "../api";
import { PageHeader } from "../components/common";
import DesktopViewer from "../components/DesktopViewer";
import { Icon } from "../components/icons";
import { href } from "../router";

// SessionDesktop shows a session's desktop (ADR 0050): the screen of its
// computer (ADR 0053), whose browser the agent drives with the browser
// tools. It opens view-only; taking control asks for the computer's lease
// (ADR 0056), and while a person holds it the agent's browser tools wait.
export default function SessionDesktop({ id }: { id: string }) {
  return (
    <section aria-labelledby="desktop-title" className="desktop-page">
      <PageHeader
        id="desktop-title"
        title="Session desktop"
        subtitle={`Session ${id}. You are watching the browser on the session's computer; take control to type into it. Opening it is recorded in the vault audit.`}
      >
        <a className="button" href={href("vault")}>
          <Icon name="vault" />
          Audit
        </a>
      </PageHeader>
      <DesktopViewer
        url={(v) => desktopURL(id, v)}
        take={(v) => api.takeDesktop(id, v)}
        release={() => api.releaseDesktop(id)}
        label="Session screen"
        refused="The connection was refused or lost. Is the session running with a desktop or a computer?"
        inControl="In control: your keyboard and mouse go to the session's browser, and the agent's browser tools wait. Without input for a while, control is handed back."
      />
    </section>
  );
}
