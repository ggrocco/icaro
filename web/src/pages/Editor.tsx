import { useEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, type Issue } from "../api";
import { assistApi } from "../assist";
import { AssistantPanel } from "../components/AssistantPanel";
import { Icon } from "../components/icons";
import { FormEditor } from "../components/FormEditor";
import { YamlEditor } from "../components/lazy";
import { RunGraph } from "../components/lazy";
import { ErrorBox, Issues, useLoad } from "../components/common";
import { draftSync } from "../draftsync";
import { canonicalJSON, parse } from "../yamldoc";
import { go } from "../router";

const TEMPLATE = `version: 1
name: my-workflow
description: Describe what this workflow does
triggers:
  - type: manual
steps:
  - id: hello
    image: mirror.gcr.io/library/alpine:3.24
    command: echo "hello" && printf '{"greeting":"hi"}' > /icaro/output.json
    outputs:
      greeting: json:greeting
`;

interface Props {
  name?: string;
  initial?: string;
  onSaved?: (name: string) => void;
  // chat opens the editor with this assistant chat beside it.
  chat?: string;
  onChatSettled?: () => void;
}

// Editor shows the form and the YAML side by side over one source text,
// validates continuously, and saves only a document the daemon accepts.
export function Editor({ name, initial, onSaved, chat, onChatSettled }: Props) {
  const [yaml, setYaml] = useState(initial ?? TEMPLATE);
  const [chatId, setChatId] = useState<string | undefined>(chat);
  const [assistOpen, setAssistOpen] = useState(chat !== undefined);
  const [assistError, setAssistError] = useState<Error | undefined>();
  // The document the chat's draft held when the chat was opened.
  const seed = useRef<string | undefined>(initial);
  const [tab, setTab] = useState<"form" | "yaml" | "json">("form");
  const [issues, setIssues] = useState<Issue[]>([]);
  // A click on the graph opens that step in the form.
  const [focus, setFocus] = useState<{ id: string; seq: number } | undefined>();
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<Error | undefined>();
  const [saved, setSaved] = useState(false);
  const schema = useLoad(api.schema, []);
  const integrations = useLoad(api.integrationDetails, []);
  const agentProfiles = useLoad(api.agentProfiles, []);
  const workflows = useLoad(api.workflows, []);
  const timer = useRef<number | undefined>(undefined);

  useEffect(() => {
    if (initial !== undefined) setYaml(initial);
  }, [initial]);

  // The person's edits become the chat's draft (debounced, and flushed
  // before a message), so the assistant's get_draft sees what is in the
  // editor.
  const sync = useMemo(() => (chatId ? draftSync((y) => assistApi.putDraft(chatId, y), seed.current, setAssistError) : undefined), [chatId]);
  useEffect(() => () => sync?.cancel(), [sync]);
  useEffect(() => sync?.edit(yaml), [sync, yaml]);

  const openAssistant = async () => {
    setAssistError(undefined);
    if (chatId) {
      setAssistOpen(true);
      return;
    }
    try {
      const d = await assistApi.create({ workflow: name, yaml });
      seed.current = yaml;
      setChatId(d.id);
      setAssistOpen(true);
    } catch (e) {
      setAssistError(e as Error);
    }
  };

  // Validate as the user types (debounced): the same structured issues as
  // the CLI, API and MCP validate_workflow.
  useEffect(() => {
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => {
      api
        .validate(yaml)
        .then((r) => setIssues(r.issues ?? []))
        .catch((e) => setIssues(e instanceof ApiError ? e.issues : [{ path: "/", message: String(e.message) }]));
    }, 350);
    return () => window.clearTimeout(timer.current);
  }, [yaml]);

  const doc = useMemo(() => parse(yaml), [yaml]);
  const spec = useMemo(() => (doc.errors.length ? undefined : doc.toJS()), [doc]);

  const save = async () => {
    setSaving(true);
    setSaveError(undefined);
    setSaved(false);
    try {
      const v = await api.validate(yaml);
      if (!v.valid) {
        setIssues(v.issues);
        setTab("yaml");
        return;
      }
      // With a chat attached, the version is recorded as the person's
      // "via assistant <chat>".
      const info = chatId ? await assistApi.apply(chatId, yaml) : await api.apply(yaml);
      setSaved(true);
      onSaved?.(info.name);
      if (!name && !chatId) go("workflows", info.name);
    } catch (e) {
      setSaveError(e as Error);
      if (e instanceof ApiError && e.issues.length) setIssues(e.issues);
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="editor-page">
      <div className="toolbar" role="toolbar" aria-label="Editor">
        <div role="tablist" aria-label="Editor mode">
          {(["form", "yaml", "json"] as const).map((t) => (
            <button key={t} role="tab" aria-selected={tab === t} className={tab === t ? "tab active" : "tab"} onClick={() => setTab(t)}>
              {t === "json" ? "Canonical JSON" : t === "yaml" ? "YAML" : "Form"}
            </button>
          ))}
        </div>
        <span className={issues.length ? "badge failed" : "badge succeeded"} aria-live="polite">
          {issues.length ? `${issues.length} issue(s)` : "valid"}
        </span>
        <button className="primary" onClick={save} disabled={saving || issues.length > 0}>
          {saving ? "Saving…" : "Validate & save"}
        </button>
        {saved && <span className="muted">Saved.</span>}
        {!assistOpen && (
          <button onClick={openAssistant}>
            <Icon name="assistant" />
            Ask the assistant
          </button>
        )}
      </div>
      {saveError && <ErrorBox error={saveError} />}
      {assistError && <ErrorBox error={assistError} />}
      <div className={assistOpen && chatId ? "with-assistant" : undefined}>
      <div className="split">
        <div className="pane">
          {tab === "form" && (
            <FormEditor
              yaml={yaml}
              onChange={setYaml}
              integrations={integrations.data ?? []}
              agentProfiles={agentProfiles.data ?? []}
              workflows={workflows.data ?? []}
              issues={issues}
              focus={focus}
              remember={name}
            />
          )}
          {tab === "yaml" && <YamlEditor label="Workflow YAML" value={yaml} onChange={setYaml} issues={issues} schema={schema.data} />}
          {tab === "json" && <pre className="code">{doc.errors.length ? "(YAML does not parse)" : canonicalJSON(doc)}</pre>}
        </div>
        <div className="pane side">
          <h2 className="h3">Graph</h2>
          {spec ? <RunGraph spec={spec} vertical onSelect={(id) => { setTab("form"); setFocus((f) => ({ id, seq: (f?.seq ?? 0) + 1 })); }} /> : <p className="muted">Fix the YAML to see the graph.</p>}
          <h2 className="h3">Issues</h2>
          {issues.length ? <Issues issues={issues} /> : <p className="muted">No issues.</p>}
        </div>
      </div>
      {assistOpen && chatId && (
        <AssistantPanel
          chatId={chatId}
          yaml={yaml}
          onAccept={(y) => {
            sync?.synced(y); // the chat's draft already holds it
            setYaml(y);
          }}
          beforeTurn={sync?.flush}
          onClose={() => setAssistOpen(false)}
          onSettled={onChatSettled}
        />
      )}
      </div>
    </div>
  );
}
