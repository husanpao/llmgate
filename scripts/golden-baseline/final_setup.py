#!/usr/bin/env python3
"""终验种子：admin/viewer、凭证、两条路由（其中一条 route 名≠upstream model）、Key。"""
import json
import sys
from pathlib import Path

import httpc

BASE = "http://127.0.0.1:4122"
ADMIN_PASS = "goldenFinal2026"
VIEWER = "golden-tmp-final-viewer"
VIEWER_PASS = "finalViewer2026"


def call(tok, method, path, body=None):
    h = {"Authorization": f"Bearer {tok}", "Content-Type": "application/json"}
    r = httpc.request(method, BASE + path, h, json.dumps(body).encode() if body is not None else None, 30)
    if r.status != 200:
        print(path, r.status, r.body[:200])
        sys.exit(1)
    return json.loads(r.body) if r.body else {}


tok = json.loads(httpc.request(
    "POST", BASE + "/api/auth/login", {"Content-Type": "application/json"},
    json.dumps({"username": "admin", "password": ADMIN_PASS}).encode(), 20).body)["token"]

r = call(tok, "POST", "/api/users", {"username": VIEWER, "password": VIEWER_PASS, "role": "user"})
cred = call(tok, "POST", "/api/credentials", {
    "name": "golden-tmp-final-cred", "provider": "seppia", "protocol": "openai",
    "base_url": "http://127.0.0.1:18091/v1", "api_key": "sk-golden-tmp-final"})

call(tok, "POST", "/api/routes", {
    "name": "design-alt-route",
    "targets": [{"credential": cred["id"], "upstream_model": "design-upstream-model"}]})
call(tok, "POST", "/api/routes", {
    "name": "qwen4-35b-a3b",
    "targets": [{"credential": cred["id"], "upstream_model": "stream-slow"}]})

admin_key = call(tok, "POST", "/api/keys", {"name": "golden-tmp-final-admin", "allowed_routes": "all"})
vtok = json.loads(httpc.request(
    "POST", BASE + "/api/auth/login", {"Content-Type": "application/json"},
    json.dumps({"username": VIEWER, "password": VIEWER_PASS}).encode(), 20).body)["token"]
viewer_key = call(vtok, "POST", "/api/keys", {"name": "golden-tmp-final-viewer", "allowed_routes": "all"})

Path("/tmp/lg-final/setup.json").write_text(json.dumps({
    "admin_key": admin_key["key"], "viewer_key": viewer_key["key"],
    "viewer_user": VIEWER}, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
print("seed_ok")
