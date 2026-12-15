#!/usr/bin/env python3
"""最小 HTTP 客户端：仅用标准库，支持逐块读取以采集 SSE 首帧时延（TTFT）。

要点：
  - 支持 HTTPS 通过环境变量代理（HTTPS_PROXY/HTTP_PROXY，CONNECT 隧道），
    并遵守 NO_PROXY；本机只放行代理出口，直连会 ETIMEDOUT/ENETUNREACH。
  - 仅使用 IPv4（环境内 IPv6 不通，getaddrinfo 会先返回 AAAA 导致连接失败）。
  - 不引入第三方依赖，保证 Go 重写回归时采集侧可无条件复跑。
"""
from __future__ import annotations

import http.client
import os
import socket
import ssl
import time
from dataclasses import dataclass, field
from urllib.parse import urlsplit

UA = "litegate-golden-recorder/1.0"


@dataclass
class Response:
    status: int
    reason: str
    http_version: str
    headers: list[tuple[str, str]]
    body: bytes
    duration_ms: int
    ttft_ms: int | None
    chunks: int
    transport_error: str | None = None
    extra: dict = field(default_factory=dict)

    def header(self, name: str) -> str | None:
        low = name.lower()
        for k, v in self.headers:
            if k.lower() == low:
                return v
        return None

    def header_map(self) -> dict[str, str]:
        out: dict[str, str] = {}
        for k, v in self.headers:
            lk = k.lower()
            out[lk] = f"{out[lk]}, {v}" if lk in out else v
        return out


def _tcp_connect(host: str, port: int, timeout: float) -> socket.socket:
    infos = socket.getaddrinfo(host, port, socket.AF_INET, socket.SOCK_STREAM)
    last: OSError | None = None
    for family, socktype, proto, _, sa in infos:
        sock = socket.socket(family, socktype, proto)
        sock.settimeout(timeout)
        try:
            sock.connect(sa)
            return sock
        except OSError as exc:
            last = exc
            sock.close()
    raise last or OSError(f"cannot connect {host}:{port}")


def _no_proxy(host: str) -> bool:
    raw = os.environ.get("NO_PROXY") or os.environ.get("no_proxy") or ""
    entries = [e.strip().lower() for e in raw.split(",") if e.strip()]
    h = host.lower()
    for e in entries:
        e = e.lstrip(".")
        if h == e or h.endswith("." + e):
            return True
    return False


def _proxy_for(scheme: str) -> str | None:
    if scheme == "https":
        return os.environ.get("HTTPS_PROXY") or os.environ.get("https_proxy")
    return os.environ.get("HTTP_PROXY") or os.environ.get("http_proxy")


def _open_tunnel(proxy_url: str, host: str, port: int, timeout: float) -> socket.socket:
    p = urlsplit(proxy_url if "//" in proxy_url else "http://" + proxy_url)
    sock = _tcp_connect(p.hostname or "127.0.0.1", p.port or 8080, timeout)
    target = f"{host}:{port}"
    req = f"CONNECT {target} HTTP/1.1\r\nHost: {target}\r\n"
    if p.username:
        import base64
        cred = f"{p.username}:{p.password or ''}".encode()
        req += "Proxy-Authorization: Basic " + base64.b64encode(cred).decode() + "\r\n"
    sock.sendall((req + "\r\n").encode())
    buf = b""
    while b"\r\n\r\n" not in buf:
        piece = sock.recv(1)
        if not piece:
            raise OSError("proxy closed during CONNECT")
        buf += piece
        if len(buf) > 8192:
            raise OSError("proxy CONNECT header too large")
    status_line = buf.split(b"\r\n", 1)[0].decode("latin-1")
    if " 200" not in status_line:
        raise OSError(f"proxy CONNECT failed: {status_line}")
    return sock


def request(method: str, url: str, headers: dict[str, str], body: bytes | None,
            timeout: float = 180.0) -> Response:
    parts = urlsplit(url)
    if parts.scheme not in ("http", "https"):
        raise ValueError(f"unsupported scheme: {parts.scheme}")
    path = parts.path or "/"
    if parts.query:
        path += "?" + parts.query

    hdrs = {"User-Agent": UA, "Accept-Encoding": "identity"}
    hdrs.update(headers)

    host = parts.hostname or ""
    port = parts.port or (443 if parts.scheme == "https" else 80)
    started = time.monotonic()
    conn = None
    try:
        proxy = None if _no_proxy(host) else _proxy_for(parts.scheme)
        if parts.scheme == "https":
            if proxy:
                raw = _open_tunnel(proxy, host, port, timeout)
                sock = ssl.create_default_context().wrap_socket(raw, server_hostname=host)
            else:
                sock = ssl.create_default_context().wrap_socket(
                    _tcp_connect(host, port, timeout), server_hostname=host)
            conn = http.client.HTTPSConnection(host, port, timeout=timeout)
        else:
            if proxy:
                sock = _open_tunnel(proxy, host, port, timeout)
                conn = http.client.HTTPConnection(host, port, timeout=timeout)
            else:
                sock = _tcp_connect(host, port, timeout)
                conn = http.client.HTTPConnection(host, port, timeout=timeout)
        conn.sock = sock  # 复用已建立的 socket，跳过 connect()

        conn.request(method, path, body=body, headers=hdrs)
        resp = conn.getresponse()
        ttft = None
        buf = bytearray()
        chunks = 0
        while True:
            piece = resp.read1(4096)  # read1 返回当前可用数据，不等满缓冲区
            if not piece:
                break
            if ttft is None:
                ttft = int((time.monotonic() - started) * 1000)
            buf.extend(piece)
            chunks += 1
        return Response(status=resp.status, reason=resp.reason,
                        http_version={10: "HTTP/1.0", 11: "HTTP/1.1"}.get(resp.version, str(resp.version)),
                        headers=resp.getheaders(), body=bytes(buf),
                        duration_ms=int((time.monotonic() - started) * 1000),
                        ttft_ms=ttft, chunks=chunks)
    except (socket.timeout, TimeoutError) as exc:
        return Response(0, "timeout", "", [], b"", int((time.monotonic() - started) * 1000),
                        None, 0, transport_error=f"timeout: {exc}")
    except Exception as exc:  # 传输层异常单独标注，绝不记为 PASS
        return Response(0, type(exc).__name__, "", [], b"", int((time.monotonic() - started) * 1000),
                        None, 0, transport_error=f"{type(exc).__name__}: {exc}")
    finally:
        if conn is not None:
            conn.close()
