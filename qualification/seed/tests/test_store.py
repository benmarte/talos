import unittest

from notes.store import MAX_TITLE_BYTES, NoteError, Store


class StoreTest(unittest.TestCase):
    def test_put_and_get(self):
        s = Store()
        self.assertEqual(s.put("a", "Title", "body"), 1)
        self.assertEqual(s.get("a"), {"title": "Title", "body": "body"})

    def test_title_limit_counts_bytes(self):
        s = Store()
        s.put("ascii", "x" * MAX_TITLE_BYTES)
        with self.assertRaises(NoteError):
            s.put("multibyte", "\u00e9" * (MAX_TITLE_BYTES // 2 + 1))

    def test_delete_bumps_version(self):
        s = Store()
        s.put("a", "t")
        self.assertTrue(s.delete("a"))
        self.assertEqual(s.version("a"), 2)
        self.assertFalse(s.delete("a"))


if __name__ == "__main__":
    unittest.main()
