import { lazy, Suspense, type ComponentProps } from "react";
import { Loading } from "./common";

// The editor (CodeMirror) and graph (React Flow) are the heavy parts of
// the bundle; load them on first use.
const YamlEditorImpl = lazy(() => import("./YamlEditor").then((m) => ({ default: m.YamlEditor })));
const RunGraphImpl = lazy(() => import("./RunGraph").then((m) => ({ default: m.RunGraph })));
// noVNC, only on a session's desktop page and a bot's watched screen.
const SessionDesktopImpl = lazy(() => import("../pages/SessionDesktop"));
const DesktopViewerImpl = lazy(() => import("./DesktopViewer"));

export function YamlEditor(props: ComponentProps<typeof YamlEditorImpl>) {
  return (
    <Suspense fallback={<Loading what="editor" />}>
      <YamlEditorImpl {...props} />
    </Suspense>
  );
}

export function RunGraph(props: ComponentProps<typeof RunGraphImpl>) {
  return (
    <Suspense fallback={<Loading what="graph" />}>
      <RunGraphImpl {...props} />
    </Suspense>
  );
}

export function SessionDesktop(props: ComponentProps<typeof SessionDesktopImpl>) {
  return (
    <Suspense fallback={<Loading what="desktop" />}>
      <SessionDesktopImpl {...props} />
    </Suspense>
  );
}

export function DesktopViewer(props: ComponentProps<typeof DesktopViewerImpl>) {
  return (
    <Suspense fallback={<Loading what="screen" />}>
      <DesktopViewerImpl {...props} />
    </Suspense>
  );
}
