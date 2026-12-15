#!/usr/bin/env python3
"""Record golden HTTP responses from a running LiteGate instance.

The recording is the compatibility baseline: run it against the Erlang release
(v1.7.4) once, commit the output, then replay the same cases against the Go
implementation with scripts/shadow_diff.py.

Volatile values (request ids, timestamps, tokens, generated ids, commits) are
normalised so that two runs differ only when behaviour differs.

Usage:
  python3 scripts/golden_record.py --base http://127.0.0.1:4000 \
      --out testdata/golden/erlang-1.7.4
"""
import argparse
import http.client
import json
import os
import re
import sys
import urllib.parse

VOLATILE_HEADERS = {
    "date", "server", "content-length", "transfer-encoding", "connection",
    "keep-alive", "etag", "last-modified", "set-cookie",
}

NORMALISERS = [
    # 24 hex character request ids
    (re.compile(r"\b[0-9a-f]{24}\b"), "<request-id>"),
    # ISO-8601 timestamps
    (re.compile(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z?"), "<timestamp>"),
    # millisecond epoch timestamps (13 digits)
    (re.compile(r"\b1[6-9]\d{11}\b"), "<epoch-ms>"),
    # gateway keys and console tokens
    (re.compile(r"\b(?:lgk|lgs)-[A-Za-z0-9_-]{8,}"), "<token>"),
    # generated identifiers: user_01J..., key_01J..., log_..., sess_...
    (re.compile(r"\b(?:user|key|log|sess|cred|route|mw|alert|ch)_[0-9A-Z]{16,}\b"), "<id>"),
    # UUIDs
    (re.compile(r"\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b"), "<uuid>"),
    # build commit reported by /api/version
    (re.compile(r'"commit"\s*:\s*"[^"]*"'), '"commit":"<commit>"'),
]


def normalise_text(text):
    for pattern, replacement in NORMALISERS:
        text = pattern.sub(replacement, text)
    return text


def normalise_body(body, content_type):
    text = body.decode("utf-8", "replace")
    text = normalise_text(text)
    if "json" in content_type:
        try:
            return json.loads(text)
        except json.JSONDecodeError:
            return text
    return text


def parse_sse(text):
    """Split an SSE body into frames of {event, data} for stable comparison."""
    frames = []
    for block in text.split("\n\n"):
        if not block.strip():
            continue
        event = "message"
        data_lines = []
        for line in block.splitlines():
            if line.startswith(":"):
                frames.append({"comment": normalise_text(line)})
                continue
            if line.startswith("event:"):
                event = line[len("event:"):].strip()
            elif line.startswith("data:"):
                data_lines.append(line[len("data:"):].lstrip())
        frames.append({"event": event, "data": normalise_text("\n".join(data_lines))})
    return frames


def request(base, method, path, body=None, headers=None, follow_redirects=False):
    parsed = urllib.parse.urlsplit(base)
    conn_cls = http.client.HTTPSConnection if parsed.scheme == "https" else http.client.HTTPConnection
    conn = conn_cls(parsed.hostname, parsed.port, timeout=60)
    url = path
    hdrs = dict(headers or {})
    payload = None
    if body is not None:
        payload = json.dumps(body).encode()
        hdrs.setdefault("Content-Type", "application/json")
    if payload is not None:
        hdrs["Content-Length"] = str(len(payload))
    conn.request(method, url, body=payload, headers=hdrs)
    resp = conn.getresponse()
    raw = resp.read()
    result = {
        "status": resp.status,
        "headers": {k.lower(): v for k, v in resp.getheaders() if k.lower() not in VOLATILE_HEADERS},
        "raw": raw,
    }
    location = resp.getheader("Location")
    if follow_redirects and resp.status in (301, 302, 303, 307, 308) and location:
        conn.close()
        return request(base, "GET", location, None, headers, False)
    conn.close()
    return result, location


def expand_env(value):
    """Replace "env:NAME" strings so secrets stay out of the case file."""
    if isinstance(value, dict):
        return {k: expand_env(v) for k, v in value.items()}
    if isinstance(value, list):
        return [expand_env(v) for v in value]
    if isinstance(value, str) and value.startswith("env:"):
        name = value[len("env:"):]
        resolved = os.environ.get(name, "")
        if not resolved:
            raise SystemExit(f"environment variable {name} is not set")
        return resolved
    return value


def resolve_password(creds):
    if "password_env" in creds:
        value = os.environ.get(creds["password_env"], "")
        if not value:
            raise SystemExit(f"environment variable {creds['password_env']} is not set")
        return value
    return creds.get("password", "")


def login(base, creds):
    (result, _) = request(base, "POST", "/api/auth/login",
                          {"username": creds["username"], "password": resolve_password(creds)})
    if result["status"] != 200:
        raise SystemExit(f"login failed: {result['status']} {result['raw'][:200]!r}")
    # Set-Cookie was filtered from the recorded headers, read it from the body's token.
    body = json.loads(result["raw"])
    return body["token"]


def record_case(base, case, tokens):
    headers = dict(case.get("headers") or {})
    who = case.get("as")
    if who:
        if who not in tokens:
            raise SystemExit(f"unknown auth principal {who!r} in case {case['name']!r}")
        headers["Authorization"] = "Bearer " + tokens[who]
    result, location = request(base, case["method"], case["path"],
                               expand_env(case.get("body")), headers)
    content_type = result["headers"].get("content-type", "")
    body = result["raw"].decode("utf-8", "replace")
    if case.get("skip_body"):
        payload = {}
    elif content_type.startswith("text/event-stream"):
        payload = {"sse": parse_sse(body)}
    else:
        payload = {"body": normalise_body(result["raw"], content_type)}
    entry = {
        "name": case["name"],
        "request": {"method": case["method"], "path": case["path"], "as": who},
        "status": result["status"],
        "headers": result["headers"],
    }
    if location:
        entry["location"] = location
    entry.update(payload)
    if case.get("known_gap"):
        entry["known_gap"] = case["known_gap"]
    return entry


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", required=True, help="base URL of the running instance")
    parser.add_argument("--cases", default="testdata/golden/cases.json")
    parser.add_argument("--out", required=True, help="directory for recorded responses")
    parser.add_argument("--only", action="append", help="record only these case names")
    args = parser.parse_args()

    with open(args.cases, encoding="utf-8") as fh:
        spec = json.load(fh)

    tokens = {}
    for name, creds in (spec.get("auth") or {}).items():
        tokens[name] = login(args.base, creds)

    os.makedirs(args.out, exist_ok=True)
    failures = 0
    for case in spec["cases"]:
        if args.only and case["name"] not in args.only:
            continue
        try:
            entry = record_case(args.base, case, tokens)
        except Exception as exc:  # noqa: BLE001 - report and continue
            print(f"FAIL {case['name']}: {exc}", file=sys.stderr)
            failures += 1
            continue
        path = os.path.join(args.out, case["name"] + ".json")
        with open(path, "w", encoding="utf-8") as fh:
            json.dump(entry, fh, indent=2, sort_keys=True, ensure_ascii=False)
            fh.write("\n")
        note = f" (known gap: {entry['known_gap']})" if entry.get("known_gap") else ""
        print(f"recorded {case['name']}: {entry['status']}{note}")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
