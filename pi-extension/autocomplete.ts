import type { AutocompleteItem, AutocompleteProvider } from "@earendil-works/pi-tui";

import type { Overview, TaskCard } from "./types.ts";

const TASK_REF = /(?:^|[ \t])#([^\s#]*)$/;
const MAX_SUGGESTIONS = 20;

function allTasks(overview: Overview | undefined): TaskCard[] {
  return (overview?.factories ?? []).flatMap((f) => (f.tasks.stages ?? []).flatMap((g) => g.tasks ?? []));
}

/** Wraps Pi's editor completion so `#<query>` suggests factory tasks as `tracker/id`. */
export function createTaskAutocompleteProvider(getOverview: () => Overview | undefined) {
  return (current: AutocompleteProvider): AutocompleteProvider => ({
    triggerCharacters: ["#"],
    async getSuggestions(lines, line, col, options) {
      const match = TASK_REF.exec((lines[line] ?? "").slice(0, col));
      const tasks = allTasks(getOverview());
      if (!match || tasks.length === 0) return current.getSuggestions(lines, line, col, options);
      const query = match[1]!;
      const needle = query.toLowerCase();
      const items: AutocompleteItem[] = tasks
        .filter((t) => [t.id, `${t.tracker}/${t.id}`, t.title, t.stage].some((s) => s.toLowerCase().includes(needle)))
        .slice(0, MAX_SUGGESTIONS)
        .map((t) => ({ value: `${t.tracker}/${t.id}`, label: `#${t.id} (${t.tracker})`, description: `[${t.stage}] ${t.title}` }));
      return { items, prefix: `#${query}` };
    },
    applyCompletion(lines, line, col, item, prefix) {
      if (!prefix.startsWith("#")) return current.applyCompletion(lines, line, col, item, prefix);
      const text = lines[line] ?? "";
      const updated = [...lines];
      updated[line] = text.slice(0, col - prefix.length) + item.value + text.slice(col);
      return { lines: updated, cursorLine: line, cursorCol: col - prefix.length + item.value.length };
    },
    shouldTriggerFileCompletion(lines, line, col) {
      return current.shouldTriggerFileCompletion?.(lines, line, col) ?? true;
    },
  });
}
