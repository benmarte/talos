import unittest

from notes.saver import Saver
from notes.store import Store


class SaverTest(unittest.TestCase):
    def setUp(self):
        self.store = Store()
        self.written = []
        self.saver = Saver(self.store, lambda i, n: self.written.append((i, n["title"])))

    def test_due_save_is_written(self):
        self.store.put("a", "t")
        self.saver.schedule("a", deadline=5)
        self.assertEqual(self.saver.flush(now=4), [])
        self.assertEqual(self.saver.flush(now=5), ["a"])

    def test_changed_note_is_not_written(self):
        self.store.put("a", "t")
        self.saver.schedule("a", deadline=5)
        self.store.put("a", "t2")
        self.assertEqual(self.saver.flush(now=9), [])

    def test_deleted_note_is_not_written(self):
        self.store.put("a", "t")
        self.saver.schedule("a", deadline=5)
        self.store.delete("a")
        self.assertEqual(self.saver.flush(now=9), [])


if __name__ == "__main__":
    unittest.main()
