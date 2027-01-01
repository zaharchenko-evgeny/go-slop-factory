package core

// Watcher is an optional interface of a Tracker or a FactProvider. ok says that whatever changes the
// part of facts it reads for the task also comes as an event, so nobody has to read it again to
// notice. on names the other tasks that part depends on.
type Watcher interface {
	Watched(envName string, facts Facts) (on []TaskRef, ok bool)
}

// Watched reports whether every change to facts comes as an event and the other tasks they depend on.
// One reader that cannot tell makes the answer no.
func (e *Engine) Watched(envName string, facts Facts) (on []TaskRef, ok bool) {
	readers := []any{e.trackers[facts.Task.Tracker]}
	for _, fp := range e.factProviders {
		readers = append(readers, fp)
	}
	for _, r := range readers {
		w, isWatcher := r.(Watcher)
		if !isWatcher {
			return nil, false
		}
		refs, ok := w.Watched(envName, facts)
		if !ok {
			return nil, false
		}
		on = append(on, refs...)
	}
	return on, true
}
