#!/usr/bin/env python3
"""Replay the golden request set against another LiteGate instance and diff.

Usage:
  python3 scripts/shadow_diff.py --base http://127.0.0.1:4000 \
      --golden testdata/golden/erlang-1.7.4

Exit code 0 when every case matches (cases marked as known gaps are reported but
do not fail the run), 1 otherwise.
"""
import argparse
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import golden_record  # noqa: E402


def diff(expected, actual, path="", out=None, limit=25):
    if out is None:
        out = []
    if len(out) >= limit:
        return out
    if type(expected) is not type(actual) and not (
        isinstance(expected, (int, float)) and isinstance(actual, (int, float))
    ):
        out.append(f"{path or '/'}: type {type(expected).__name__} != {type(actual).__name__}"
                   f" ({expected!r} != {actual!r})")
        return out
    if isinstance(expected, dict):
        for key in sorted(set(expected) | set(actual)):
            if key not in expected:
                out.append(f"{path}/{key}: unexpected field ({actual[key]!r})")
            elif key not in actual:
                out.append(f"{path}/{key}: missing field (expected {expected[key]!r})")
            else:
                diff(expected[key], actual[key], f"{path}/{key}", out, limit)
            if len(out) >= limit:
                break
        return out
    if isinstance(expected, list):
        if len(expected) != len(actual):
            out.append(f"{path or '/'}: length {len(expected)} != {len(actual)}")
            return out
        for i, (e, a) in enumerate(zip(expected, actual)):
            diff(e, a, f"{path}[{i}]", out, limit)
            if len(out) >= limit:
                break
        return out
    if expected != actual:
        out.append(f"{path or '/'}: {expected!r} != {actual!r}")
    return out


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", required=True)
    parser.add_argument("--cases", default="testdata/golden/cases.json")
    parser.add_argument("--golden", required=True, help="directory with recorded responses")
    parser.add_argument("--only", action="append")
    parser.add_argument("--max-diff", type=int, default=25)
    args = parser.parse_args()

    with open(args.cases, encoding="utf-8") as fh:
        spec = json.load(fh)

    tokens = {}
    for name, creds in (spec.get("auth") or {}).items():
        try:
            tokens[name] = golden_record.login(args.base, creds)
        except SystemExit as exc:
            print(f"BLOCKED cannot log in as {name}: {exc}", file=sys.stderr)
            return 2

    matched = gaps = failed = skipped = 0
    for case in spec["cases"]:
        if args.only and case["name"] not in args.only:
            continue
        path = os.path.join(args.golden, case["name"] + ".json")
        if not os.path.exists(path):
            print(f"SKIP  {case['name']}: no golden file")
            skipped += 1
            continue
        with open(path, encoding="utf-8") as fh:
            expected = json.load(fh)
        try:
            actual = golden_record.record_case(args.base, case, tokens)
        except Exception as exc:  # noqa: BLE001
            print(f"FAIL  {case['name']}: {exc}")
            failed += 1
            continue

        problems = diff(
            {k: expected.get(k) for k in ("status", "headers", "body", "sse", "location") if k in expected},
            {k: actual.get(k) for k in ("status", "headers", "body", "sse", "location") if k in expected},
            limit=args.max_diff,        )
        if not problems:
            print(f"PASS  {case['name']}")
            matched += 1
            continue
        if expected.get("known_gap"):
            print(f"GAP   {case['name']}: {expected['known_gap']}")
            gaps += 1
            for line in problems:
                print(f"        {line}")
            continue
        print(f"FAIL  {case['name']}")
        for line in problems:
            print(f"        {line}")
        failed += 1

    print(f"\nmatched={matched} gaps={gaps} failed={failed} skipped={skipped}")
    return 0 if failed == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
