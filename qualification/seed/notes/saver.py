"""Deferred saves: a save runs at its deadline only if nothing changed since."""


class Saver:
    def __init__(self, store, sink):
        self._store = store
        self._sink = sink
        self._pending = {}

    def schedule(self, note_id, deadline):
        self._pending[note_id] = (self._store.version(note_id), deadline)

    def cancel(self, note_id):
        return self._pending.pop(note_id, None) is not None

    def flush(self, now):
        """Write every due save whose note is unchanged; return the ids written."""
        written = []
        for note_id in sorted(self._pending):
            version, deadline = self._pending[note_id]
            if deadline > now:
                continue
            del self._pending[note_id]
            note = self._store.get(note_id)
            if note is None or self._store.version(note_id) != version:
                continue
            self._sink(note_id, note)
            written.append(note_id)
        return written
