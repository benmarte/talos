"""In-memory notes with a title limit counted in UTF-8 bytes."""

MAX_TITLE_BYTES = 40


class NoteError(ValueError):
    """A note cannot be stored as given."""


class Store:
    def __init__(self):
        self._notes = {}
        self._versions = {}

    def put(self, note_id, title, body=""):
        if not isinstance(note_id, str) or not note_id:
            raise NoteError("note id must be a non-empty string")
        if len(title.encode("utf-8")) > MAX_TITLE_BYTES:
            raise NoteError("title is longer than %d bytes" % MAX_TITLE_BYTES)
        self._notes[note_id] = {"title": title, "body": body}
        self._versions[note_id] = self._versions.get(note_id, 0) + 1
        return self._versions[note_id]

    def get(self, note_id):
        note = self._notes.get(note_id)
        return None if note is None else dict(note)

    def version(self, note_id):
        return self._versions.get(note_id, 0)

    def delete(self, note_id):
        if self._notes.pop(note_id, None) is None:
            return False
        self._versions[note_id] = self._versions.get(note_id, 0) + 1
        return True

    def ids(self):
        return sorted(self._notes)
