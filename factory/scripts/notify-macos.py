#!/usr/bin/env python3
"""Minimal stdio JSON-RPC 2.0 notification channel for macOS desktop alerts."""
import json
import subprocess
import sys


def notify(title: str, text: str) -> None:
    script = "on run argv\ndisplay notification (item 2 of argv) with title (item 1 of argv)\nend run"
    try:
        subprocess.run(["osascript", "-e", script, title, text], check=False, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    except Exception as exc:
        print(f"notify-macos fallback: {title}: {text} ({exc})", file=sys.stderr, flush=True)


def main() -> None:
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
        except Exception as exc:
            print(json.dumps({"jsonrpc": "2.0", "id": None, "error": {"code": -32700, "message": str(exc)}}), flush=True)
            continue
        req_id = req.get("id")
        method = req.get("method")
        params = req.get("params") or {}
        if method == "channel.send":
            msg = params.get("message") or {}
            title = str(msg.get("title") or "Factory")
            text = str(msg.get("text") or "")
            notify(title, text)
            print(json.dumps({"jsonrpc": "2.0", "id": req_id, "result": {}}), flush=True)
        else:
            print(json.dumps({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32601, "message": f"unknown method {method}"}}), flush=True)


if __name__ == "__main__":
    main()
