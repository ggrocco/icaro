// Per-browser view preferences, such as which step cards are collapsed.
// They are conveniences for one viewer, so they live in localStorage, not
// in the daemon. Storage can be missing or throw (a private window,
// blocked site data); every read then finds nothing and every write is
// dropped.

type Store = Pick<Storage, "getItem" | "setItem" | "removeItem">;

function local(): Store | undefined {
  try {
    return globalThis.localStorage;
  } catch {
    return undefined;
  }
}

const collapsedKey = (workflow: string) => `icaro.editor.collapsed.${workflow}`;

// loadCollapsed returns the ids of the steps collapsed in this workflow's
// editor on an earlier visit.
export function loadCollapsed(workflow: string, store: Store | undefined = local()): Set<string> {
  try {
    const v: unknown = JSON.parse(store?.getItem(collapsedKey(workflow)) ?? "[]");
    return new Set(Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : []);
  } catch {
    return new Set();
  }
}

// saveCollapsed remembers the collapsed step ids; none clears the entry.
export function saveCollapsed(workflow: string, ids: Iterable<string>, store: Store | undefined = local()) {
  const list = [...new Set(ids)].sort();
  try {
    if (list.length) store?.setItem(collapsedKey(workflow), JSON.stringify(list));
    else store?.removeItem(collapsedKey(workflow));
  } catch {
    // Full or blocked storage: the state just isn't remembered.
  }
}
