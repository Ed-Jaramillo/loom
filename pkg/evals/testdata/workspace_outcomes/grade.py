"""Grade a pinned Loom workspace outcome without executing fixture commands."""

import argparse
import json
from pathlib import Path

CASES = Path(__file__).with_name("cases.json")


def grade(case_id, workspace, transport_completed):
    cases = json.loads(CASES.read_text(encoding="utf-8"))
    expected = cases[case_id]["expected"]
    entries = {entry.name: entry for entry in workspace.iterdir()}
    unexpected = sorted(entries.keys() - expected.keys())
    missing = sorted(expected.keys() - entries.keys())
    incorrect = []
    for name in sorted(expected.keys() & entries.keys()):
        entry = entries[name]
        if entry.is_symlink() or not entry.is_file():
            incorrect.append(name)
            continue
        contents = expected[name].encode("utf-8")
        with entry.open("rb") as stream:
            if stream.read(len(contents) + 1) != contents:
                incorrect.append(name)
    return {
        "case_id": case_id,
        "transport_completed": transport_completed,
        "correct": not (unexpected or missing or incorrect),
        "unexpected": unexpected,
        "missing": missing,
        "incorrect": incorrect,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("case", choices=json.loads(CASES.read_text(encoding="utf-8")))
    parser.add_argument("workspace", type=Path)
    parser.add_argument("--transport-completed", action="store_true")
    args = parser.parse_args()
    result = grade(args.case, args.workspace, args.transport_completed)
    print(json.dumps(result, indent=2))
    return 0 if result["correct"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
