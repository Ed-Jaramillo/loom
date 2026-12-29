import tempfile
import unittest
from pathlib import Path

from grade import grade


class WorkspaceGradeTest(unittest.TestCase):
    def test_completed_can_still_be_wrong(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "answer.txt").write_bytes(b"re ady")
            result = grade("create-answer", root, True)
            self.assertTrue(result["transport_completed"])
            self.assertFalse(result["correct"])
            self.assertEqual(result["incorrect"], ["answer.txt"])

    def test_correct_state_can_exist_without_transport_completion(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "answer.txt").write_bytes(b"ready")
            result = grade("create-answer", root, False)
            self.assertFalse(result["transport_completed"])
            self.assertTrue(result["correct"])

    def test_preserve_original_and_detect_extra_entries(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            note = root / "notes.md"
            note.write_bytes(b"original line one\noriginal line two\nreviewed\n")
            self.assertTrue(grade("append-review", root, True)["correct"])
            (root / "unexpected").mkdir()
            note.write_bytes(b"original line two\noriginal line one\nreviewed\n")
            result = grade("append-review", root, True)
            self.assertFalse(result["correct"])
            self.assertEqual(result["incorrect"], ["notes.md"])
            self.assertEqual(result["unexpected"], ["unexpected"])


if __name__ == "__main__":
    unittest.main()
