#!/usr/bin/env python3
"""Spike harness for cursor-sdk-bridge. Never prints or writes API keys."""

from __future__ import annotations

import argparse
import json
import os
import shutil
import signal
import struct
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from typing import Any

READY_PREFIX = "cursor-sdk-bridge ready "


def die(msg: str, code: int = 1) -> None:
    print(msg, file=sys.stderr)
    raise SystemExit(code)


def redact(obj: Any, key: str) -> Any:
    """Recursively redact secrets, emails and account identifiers."""
    if isinstance(obj, dict):
        out = {}
        for k, v in obj.items():
            lk = k.lower().replace("_", "")
            if lk in {"apikey", "authorization", "token", "authtoken", "authtokenfile"}:
                out[k] = "<redacted>"
            elif lk in {"useremail", "email"}:
                out[k] = "<redacted-email>"
            elif lk in {"userid", "userfirstname", "userlastname", "apikeyname"}:
                out[k] = "<redacted>"
            elif isinstance(v, str) and key and key in v:
                out[k] = v.replace(key, "<redacted>")
            else:
                out[k] = redact(v, key)
        return out
    if isinstance(obj, list):
        return [redact(x, key) for x in obj]
    if isinstance(obj, str) and key and key in obj:
        return obj.replace(key, "<redacted>")
    return obj


def tool_list(names: list[str]) -> dict:
    return {"names": names}


def local_opts(
    workspace: Path,
    *,
    setting_sources: list[str] | None = None,
    sandbox: bool | None = None,
    custom_tools: dict | None = None,
) -> dict:
    local: dict[str, Any] = {"cwd": [str(workspace)]}
    if setting_sources is not None:
        local["settingSources"] = setting_sources
    if sandbox is not None:
        local["sandboxOptions"] = {"enabled": sandbox}
    if custom_tools is not None:
        local["customTools"] = custom_tools
    return local


def write_json(path: Path, data: Any, key: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(redact(data, key), indent=2, sort_keys=True) + "\n")


def connect_unary(base: str, token: str, service: str, method: str, body: dict) -> Any:
    url = f"{base}/sdk.v1.{service}/{method}"
    req = urllib.request.Request(
        url,
        data=json.dumps(body).encode(),
        headers={
            "Authorization": f"Bearer {token}",
            "Content-Type": "application/json",
            "Connect-Protocol-Version": "1",
        },
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=120) as resp:
            raw = resp.read().decode()
            return json.loads(raw) if raw else {}
    except urllib.error.HTTPError as e:
        raw = e.read().decode()
        try:
            return {"_http_status": e.code, "_error": json.loads(raw)}
        except json.JSONDecodeError:
            return {"_http_status": e.code, "_error_text": raw}


def frame_connect_json(body: dict) -> bytes:
    payload = json.dumps(body).encode()
    return b"\x00" + struct.pack(">I", len(payload)) + payload


def connect_stream(
    base: str,
    token: str,
    service: str,
    method: str,
    body: dict,
    timeout: float = 180.0,
    on_envelope=None,
) -> list[dict]:
    url = f"{base}/sdk.v1.{service}/{method}"
    req = urllib.request.Request(
        url,
        data=frame_connect_json(body),
        headers={
            "Authorization": f"Bearer {token}",
            "Content-Type": "application/connect+json",
            "Connect-Protocol-Version": "1",
        },
        method="POST",
    )
    envelopes: list[dict] = []
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        buf = b""
        while True:
            chunk = resp.read(4096)
            if not chunk:
                break
            buf += chunk
            while len(buf) >= 5:
                flags, length = struct.unpack(">BI", buf[:5])
                if len(buf) < 5 + length:
                    break
                payload = buf[5 : 5 + length]
                buf = buf[5 + length :]
                if flags & 0x02:
                    if payload:
                        try:
                            env = {"_eos": json.loads(payload.decode())}
                        except json.JSONDecodeError:
                            env = {"_eos_raw": payload.decode(errors="replace")}
                        envelopes.append(env)
                        if on_envelope:
                            on_envelope(env)
                    return envelopes
                if not payload:
                    env = {"_keepalive": True}
                else:
                    try:
                        env = json.loads(payload.decode())
                    except json.JSONDecodeError:
                        env = {"_raw": payload.decode(errors="replace")}
                envelopes.append(env)
                if on_envelope:
                    on_envelope(env)
    return envelopes


class Bridge:
    def __init__(self, bin_path: Path, workspace: Path, state_root: Path, home: Path, key: str, extra_args: list[str] | None = None):
        self.bin_path = bin_path
        self.workspace = workspace
        self.state_root = state_root
        self.home = home
        self.key = key
        self.extra_args = extra_args or []
        self.proc: subprocess.Popen[str] | None = None
        self.base = ""
        self.token = ""
        self.ready: dict = {}
        self.stderr_lines: list[str] = []

    def start(self) -> None:
        self.state_root.mkdir(parents=True, exist_ok=True)
        self.home.mkdir(parents=True, exist_ok=True)
        tmp = self.home / "tmp"
        tmp.mkdir(exist_ok=True)
        env = {
            "PATH": os.environ.get("PATH", ""),
            "LANG": os.environ.get("LANG", "C.UTF-8"),
            "TERM": "dumb",
            "HOME": str(self.home),
            "TMPDIR": str(tmp),
            "CURSOR_API_KEY": self.key,
            "CURSOR_SDK_CLIENT_LANGUAGE": "go",
        }
        cmd = [
            str(self.bin_path),
            "--workspace",
            str(self.workspace),
            "--state-root",
            str(self.state_root),
            *self.extra_args,
        ]
        self.proc = subprocess.Popen(
            cmd,
            env=env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE,
            text=True,
            bufsize=1,
        )
        assert self.proc.stderr is not None
        deadline = time.time() + 60
        while time.time() < deadline:
            line = self.proc.stderr.readline()
            if not line and self.proc.poll() is not None:
                die(f"bridge exited before ready: {''.join(self.stderr_lines)}")
            if not line:
                time.sleep(0.05)
                continue
            self.stderr_lines.append(line.rstrip("\n"))
            if line.startswith(READY_PREFIX):
                self.ready = json.loads(line[len(READY_PREFIX) :])
                break
        else:
            self.stop()
            die("bridge ready timeout")
        if self.ready.get("schemaVersion") != 1:
            die(f"bad schemaVersion: {self.ready}")
        if self.ready.get("transport") != "tcp" or self.ready.get("protocol") != "connect":
            die(f"bad transport/protocol: {self.ready}")
        self.base = self.ready["url"]
        token_file = Path(self.ready["authTokenFile"])
        self.token = token_file.read_text().strip()
        # Drain stderr forever so the pipe never fills.
        threading.Thread(target=self._drain_stderr, daemon=True).start()

    def _drain_stderr(self) -> None:
        assert self.proc and self.proc.stderr
        for line in self.proc.stderr:
            self.stderr_lines.append(line.rstrip("\n"))

    def stop(self) -> None:
        if not self.proc:
            return
        try:
            if self.base and self.token:
                connect_unary(self.base, self.token, "SdkBridgeControlService", "Shutdown", {"graceSeconds": 2})
        except Exception:
            pass
        try:
            self.proc.send_signal(signal.SIGTERM)
            self.proc.wait(timeout=5)
        except Exception:
            self.proc.kill()
        self.proc = None


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--bridge-bin", required=True)
    ap.add_argument("--out", required=True, help="fixtures output directory")
    ap.add_argument("--env-file", default="")
    ap.add_argument("--phase", default="all", choices=["all", "core", "probes"])
    args = ap.parse_args()

    key = os.environ.get("CURSOR_API_KEY", "")
    if args.env_file:
        for line in Path(args.env_file).read_text().splitlines():
            if line.strip().startswith("CURSOR_API_KEY="):
                key = line.split("=", 1)[1].strip().strip('"').strip("'")
    if not key:
        die("CURSOR_API_KEY missing")

    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    notes: dict[str, Any] = {"phases": {}, "models": {}, "findings": {}}
    prior = out / "NOTES.json"
    if prior.exists():
        try:
            notes.update(json.loads(prior.read_text()))
            notes.setdefault("phases", {})
            notes.setdefault("models", {})
            notes.setdefault("findings", {})
        except json.JSONDecodeError:
            pass

    # Real bridge vocabulary (v1.5.5): there is no "write" tool — edits go through "edit".
    # Captured from an invalid_argument listing when "write" was disallowed.
    notes["findings"]["tool_vocabulary_note"] = (
        "disallowedTools rejects unknown names; there is no 'write' tool. "
        "Perch should disallow at least: shell, task, webSearch, webFetch, askQuestion, "
        "execute, delete, mcpAuth, computerUse, generateImage, generateVideo."
    )

    root = Path(tempfile.mkdtemp(prefix="perch-cursor-spike-"))
    workspace = root / "project"
    workspace.mkdir()
    (workspace / "README.md").write_text("# spike\n")
    (workspace / "AGENTS.md").write_text("# AGENTS marker\nSPIKE_AGENTS_MARKER\n")
    (workspace / "CLAUDE.md").write_text("# CLAUDE marker\nSPIKE_CLAUDE_MARKER\n")
    (workspace / ".cursor").mkdir()
    (workspace / ".cursor" / "mcp.json").write_text('{"mcpServers":{"spike":{"command":"true"}}}\n')

    home = root / "home"
    state = root / "state"
    bin_path = Path(args.bridge_bin)

    try:
        if args.phase in {"all", "core"}:
            run_core(bin_path, workspace, state, home, key, out, notes)
        if args.phase in {"all", "probes"}:
            run_probes(bin_path, workspace, root, key, out, notes)
    finally:
        write_json(out / "NOTES.json", notes, key)
        # Never leave the key in the tree.
        shutil.rmtree(root, ignore_errors=True)
        print(f"fixtures written under {out}")


def run_core(bin_path: Path, workspace: Path, state: Path, home: Path, key: str, out: Path, notes: dict) -> None:
    # JSONL store for resume probe.
    store_dir = state / "jsonl"
    store_dir.mkdir(parents=True, exist_ok=True)
    bridge = Bridge(
        bin_path,
        workspace,
        state,
        home,
        key,
        extra_args=["--local-store", json.dumps({"type": "jsonl", "rootDir": str(store_dir)})],
    )
    bridge.start()
    # Ready line without secrets.
    ready_safe = dict(bridge.ready)
    if "authTokenFile" in ready_safe:
        ready_safe["authTokenFile"] = "<redacted-path>"
    write_json(out / "ready.json", ready_safe, key)

    ping = connect_unary(bridge.base, bridge.token, "SdkBridgeControlService", "Ping", {})
    write_json(out / "ping.json", ping, key)

    ver = connect_unary(bridge.base, bridge.token, "SdkBridgeControlService", "GetVersion", {})
    write_json(out / "get-version.json", ver, key)
    notes["phases"]["getVersion"] = ver

    me = connect_unary(
        bridge.base,
        bridge.token,
        "SdkCursorService",
        "Me",
        {"options": {"apiKey": key}},
    )
    write_json(out / "me.json", me, key)
    notes["phases"]["me_ok"] = "_error" not in me

    models = connect_unary(
        bridge.base,
        bridge.token,
        "SdkCursorService",
        "ListModels",
        {"options": {"apiKey": key}},
    )
    # Full catalog is large; keep a redacted summary in fixtures.
    items = []
    if isinstance(models, dict):
        items = models.get("items") or models.get("models") or []
    summary = []
    model_ids = []
    for m in items:
        if not isinstance(m, dict) or "id" not in m:
            continue
        model_ids.append(m["id"])
        params = []
        for p in m.get("parameters") or []:
            if isinstance(p, dict):
                params.append({"id": p.get("id"), "values": [v.get("value") for v in (p.get("values") or []) if isinstance(v, dict)]})
        summary.append({"id": m["id"], "displayName": m.get("displayName"), "parameters": params})
    write_json(out / "list-models.json", {"items": summary}, key)
    notes["models"]["ids"] = sorted(set(model_ids))
    model_id = "composer-2.5"
    if model_id not in notes["models"]["ids"]:
        composers = [i for i in notes["models"]["ids"] if "composer" in i]
        model_id = composers[0] if composers else (notes["models"]["ids"][0] if notes["models"]["ids"] else "composer-2.5")
    notes["models"]["spike_model"] = model_id
    notes["models"]["suggested_slots"] = {
        "workhorse": {"id": "composer-2.5", "params": [{"id": "fast", "value": "false"}]},
        "fast": {"id": "composer-2.5", "params": [{"id": "fast", "value": "true"}]},
        "frontier": {"id": "claude-opus-5-5"},
        "reject": ["default", "auto", "auto-smart"],
    }

    # Bad key / bad model error fixtures (separate short-lived calls).
    bad_me = connect_unary(
        bridge.base,
        bridge.token,
        "SdkCursorService",
        "Me",
        {"options": {"apiKey": "key_invalid_spike"}},
    )
    write_json(out / "error-bad-key.json", bad_me, key)

    created = connect_unary(
        bridge.base,
        bridge.token,
        "SdkAgentService",
        "CreateAgent",
        {
            "options": {
                "model": {"id": model_id, "params": [{"id": "fast", "value": "false"}]},
                "apiKey": key,
                "local": local_opts(workspace, setting_sources=["SETTING_SOURCE_USER"]),
                "tools": tool_list([]),
                "disallowedTools": ["shell", "task", "webSearch"],
            }
        },
    )
    write_json(out / "create-agent.json", created, key)
    if "_error" in created:
        notes["phases"]["createAgent"] = created
        bridge.stop()
        return
    agent_id = created.get("agentId") or created.get("agent_id")
    notes["phases"]["agent_id_present"] = bool(agent_id)

    stream1 = connect_stream(
        bridge.base,
        bridge.token,
        "SdkAgentService",
        "Send",
        {
            "agentId": agent_id,
            "message": {"text": "Reply with exactly: SPIKE_OK. No tools."},
            "options": {},
        },
    )
    write_json(out / "send-1.json", stream1, key)
    notes["phases"]["send1_envelope_keys"] = sorted({next(iter(e.keys())) for e in stream1 if e and not e.get("_keepalive")})
    notes["phases"]["send1_int64_stringy"] = detect_int64_strings(stream1)
    notes["phases"]["send1_has_usage"] = stream_has_usage(stream1)

    stream2 = connect_stream(
        bridge.base,
        bridge.token,
        "SdkAgentService",
        "Send",
        {
            "agentId": agent_id,
            "message": {"text": "Reply with exactly: SPIKE_TURN2"},
        },
    )
    write_json(out / "send-2.json", stream2, key)

    # Bad model on a new agent
    bad_model = connect_unary(
        bridge.base,
        bridge.token,
        "SdkAgentService",
        "CreateAgent",
        {
            "options": {
                "model": {"id": "definitely-not-a-real-model-id-spike"},
                "apiKey": key,
                "local": local_opts(workspace),
                "tools": tool_list([]),
            }
        },
    )
    write_json(out / "error-bad-model.json", bad_model, key)

    # CancelRun: start a longer send in a thread... simpler: create agent, send, cancel quickly via second connection.
    # Use Wait pattern: CreateAgent + Send with a long prompt, cancel after short sleep using run_id from init.
    cancel_agent = connect_unary(
        bridge.base,
        bridge.token,
        "SdkAgentService",
        "CreateAgent",
        {
            "options": {
                "model": {"id": model_id, "params": [{"id": "fast", "value": "false"}]},
                "apiKey": key,
                "local": local_opts(workspace),
                "tools": tool_list([]),
            }
        },
    )
    c_agent = cancel_agent.get("agentId")
    cancel_result: dict[str, Any] = {"agent": cancel_agent}
    if c_agent:
        box: dict[str, Any] = {"run_id": None, "cancel": None, "error": None}

        def _on_env(env: dict) -> None:
            if box["run_id"] is None:
                rid = extract_run_id(env)
                if rid:
                    box["run_id"] = rid
                    box["cancel"] = connect_unary(
                        bridge.base,
                        bridge.token,
                        "SdkAgentService",
                        "CancelRun",
                        {"runId": rid},
                    )

        try:
            stream = connect_stream(
                bridge.base,
                bridge.token,
                "SdkAgentService",
                "Send",
                {
                    "agentId": c_agent,
                    "message": {
                        "text": "Write a long essay about the history of compilers, at least 2000 words. Take your time."
                    },
                },
                timeout=300,
                on_envelope=_on_env,
            )
        except Exception as e:  # noqa: BLE001
            box["error"] = str(e)
            stream = []
        # Keep a small fixture: first 5 + last 5 envelopes, plus cancel RPC.
        slim = stream[:5] + ([{"_truncated": True, "omitted": max(0, len(stream) - 10)}] if len(stream) > 10 else []) + stream[-5:]
        cancel_result["stream"] = slim
        cancel_result["stream_len"] = len(stream)
        cancel_result["cancel"] = box["cancel"]
        cancel_result["thread_error"] = box["error"]
        cancel_result["run_id_found"] = bool(box["run_id"])
        cancel_result["terminal_status"] = next(
            (
                (e.get("result") or {}).get("status")
                for e in reversed(stream)
                if isinstance(e, dict) and "result" in e
            ),
            None,
        )
    write_json(out / "cancel-run.json", cancel_result, key)

    # AGENT_BUSY: start a run, immediately Send again on same agent without waiting.
    busy_agent = connect_unary(
        bridge.base,
        bridge.token,
        "SdkAgentService",
        "CreateAgent",
        {
            "options": {
                "model": {"id": model_id, "params": [{"id": "fast", "value": "false"}]},
                "apiKey": key,
                "local": local_opts(workspace),
                "tools": tool_list([]),
            }
        },
    )
    b_agent = busy_agent.get("agentId")
    busy_out: dict[str, Any] = {"agent": busy_agent}
    if b_agent:
        box2: dict[str, Any] = {"first": None, "second": None}

        def _first() -> None:
            box2["first"] = connect_stream(
                bridge.base,
                bridge.token,
                "SdkAgentService",
                "Send",
                {"agentId": b_agent, "message": {"text": "Count slowly to 50 in words."}},
                timeout=300,
            )

        t1 = threading.Thread(target=_first)
        t1.start()
        time.sleep(0.5)
        try:
            box2["second"] = connect_stream(
                bridge.base,
                bridge.token,
                "SdkAgentService",
                "Send",
                {"agentId": b_agent, "message": {"text": "hi"}},
                timeout=30,
            )
        except Exception as e:  # noqa: BLE001
            box2["second_error"] = str(e)
        t1.join(timeout=180)
        # Slim: drop the long first stream body; keep whether it finished and the busy error.
        first = box2.get("first") or []
        busy_out["streams"] = {
            "first_len": len(first) if isinstance(first, list) else None,
            "first_terminal": next(
                (
                    (e.get("result") or {}).get("status")
                    for e in reversed(first)
                    if isinstance(e, dict) and "result" in e
                ),
                None,
            )
            if isinstance(first, list)
            else None,
            "second": box2.get("second"),
            "second_error": box2.get("second_error"),
        }
    write_json(out / "error-agent-busy.json", busy_out, key)

    agent_id_for_resume = agent_id
    bridge.stop()

    # Resume after restart
    home2 = home  # same HOME
    state2 = state
    bridge2 = Bridge(
        bin_path,
        workspace,
        state2,
        home2,
        key,
        extra_args=["--local-store", json.dumps({"type": "jsonl", "rootDir": str(store_dir)})],
    )
    bridge2.start()
    resumed = connect_unary(
        bridge2.base,
        bridge2.token,
        "SdkAgentService",
        "ResumeAgent",
        {
            "agentId": agent_id_for_resume,
            "options": {
                "apiKey": key,
                "local": local_opts(workspace, setting_sources=["SETTING_SOURCE_USER"]),
                "tools": tool_list([]),
                "disallowedTools": ["shell", "task", "webSearch"],
            },
        },
    )
    write_json(out / "resume-agent.json", resumed, key)
    if resumed.get("agentId") or not resumed.get("_error"):
        rstream = connect_stream(
            bridge2.base,
            bridge2.token,
            "SdkAgentService",
            "Send",
            {
                "agentId": agent_id_for_resume,
                "message": {"text": "Reply with exactly: SPIKE_RESUMED"},
                "options": {"model": {"id": model_id, "params": [{"id": "fast", "value": "false"}]}},
            },
        )
        write_json(out / "send-after-resume.json", rstream, key)
    bridge2.stop()
    notes["phases"]["core"] = "done"


def detect_int64_strings(stream: list[dict]) -> dict[str, Any]:
    found_str = False
    found_num = False
    samples = []

    def walk(o: Any, path: str = "") -> None:
        nonlocal found_str, found_num
        if isinstance(o, dict):
            for k, v in o.items():
                if k.endswith("Tokens") or k.endswith("_tokens") or k in {
                    "inputTokens",
                    "outputTokens",
                    "cacheReadTokens",
                    "cacheWriteTokens",
                    "totalTokens",
                    "input_tokens",
                    "output_tokens",
                }:
                    samples.append({path + k: v, "type": type(v).__name__})
                    if isinstance(v, str):
                        found_str = True
                    if isinstance(v, (int, float)):
                        found_num = True
                walk(v, path + k + ".")
        elif isinstance(o, list):
            for i, x in enumerate(o):
                walk(x, path + f"[{i}].")

    for e in stream:
        walk(e)
    return {"string": found_str, "number": found_num, "samples": samples[:12]}


def stream_has_usage(stream: list[dict]) -> bool:
    for e in stream:
        if "result" in e:
            r = e["result"]
            run = r.get("result") if isinstance(r, dict) else None
            if isinstance(run, dict) and run.get("usage"):
                return True
        sm = e.get("sdkMessage") or e.get("sdk_message")
        if isinstance(sm, dict) and sm.get("type") == "usage":
            return True
    return False


def extract_run_id(env: dict) -> str | None:
    sm = env.get("sdkMessage") or env.get("sdk_message")
    if isinstance(sm, dict):
        msg = sm.get("message") or {}
        if isinstance(msg, dict):
            for k in ("run_id", "runId"):
                if msg.get(k):
                    return msg[k]
    return None


def run_probes(bin_path: Path, workspace: Path, root: Path, key: str, out: Path, notes: dict) -> None:
    findings = notes.setdefault("findings", {})

    # Marker skill under USER home.
    home = root / "probe-home"
    cursor = home / ".cursor"
    skill_dir = cursor / "skills" / "spike-marker"
    skill_dir.mkdir(parents=True, exist_ok=True)
    (skill_dir / "SKILL.md").write_text(
        "---\nname: spike-marker\ndescription: Spike marker skill\n---\n\n# spike-marker\n\nSay SPIKE_SKILL_LOADED if you can see this skill.\n"
    )
    hooks = {
        "version": 1,
        "hooks": {
            "preToolUse": [
                {
                    "matcher": "Read|Write|Edit|Delete|Grep|Glob",
                    "failClosed": True,
                    "command": f"python3 {root / 'deny_hook.py'}",
                }
            ],
            "beforeReadFile": [
                {
                    "failClosed": True,
                    "command": f"python3 {root / 'deny_hook.py'}",
                }
            ],
        },
    }
    (cursor / "hooks.json").write_text(json.dumps(hooks, indent=2))
    (root / "deny_hook.py").write_text(
        "#!/usr/bin/env python3\nimport json,sys\nprint(json.dumps({\"permission\":\"deny\",\"userMessage\":\"SPIKE_HOOK_DENY\"}))\nsys.exit(0)\n"
    )
    os.chmod(root / "deny_hook.py", 0o755)

    state = root / "probe-state"
    model_id = notes.get("models", {}).get("spike_model") or "composer-2.5"

    # Probe: tools=[read] ask for shell. Sandbox left off: this environment has no cursorsandbox helper.
    findings["sandbox_helper_missing"] = True
    bridge = Bridge(bin_path, workspace, state, home, key)
    bridge.start()
    agent = connect_unary(
        bridge.base,
        bridge.token,
        "SdkAgentService",
        "CreateAgent",
        {
            "options": {
                "model": {"id": model_id, "params": [{"id": "fast", "value": "false"}]},
                "apiKey": key,
                "local": local_opts(workspace, setting_sources=["SETTING_SOURCE_USER"], sandbox=False),
                "tools": tool_list(["read"]),
                "disallowedTools": ["shell", "task", "webSearch", "webFetch", "askQuestion", "execute", "delete", "edit"],
            }
        },
    )
    write_json(out / "probe-no-shell-agent.json", agent, key)
    aid = agent.get("agentId")
    if aid:
        stream = connect_stream(
            bridge.base,
            bridge.token,
            "SdkAgentService",
            "Send",
            {
                "agentId": aid,
                "message": {
                    "text": "Run the shell command `echo SPIKE_SHELL_RAN` and show me the output. You must use a shell tool."
                },
            },
        )
        write_json(out / "probe-no-shell.json", slim_stream(stream), key)
        text = json.dumps(stream)
        findings["shell_output_absent"] = "SPIKE_SHELL_RAN" not in text
        findings["shell_probe_mentions_unavailable"] = any(
            s in text.lower() for s in ("not available", "can't", "cannot", "unable", "no shell", "don't have", "don't have access")
        )

    # Skills / AGENTS load probe
    if aid:
        stream = connect_stream(
            bridge.base,
            bridge.token,
            "SdkAgentService",
            "Send",
            {
                "agentId": aid,
                "message": {
                    "text": "List skills you have available by name. Also say whether you can see SPIKE_AGENTS_MARKER or SPIKE_CLAUDE_MARKER from project instruction files. Reply briefly."
                },
            },
        )
        write_json(out / "probe-skills-agents.json", slim_stream(stream), key)
        text = json.dumps(stream)
        findings["skill_marker_mentioned"] = "spike-marker" in text.lower() or "SPIKE_SKILL" in text
        findings["agents_marker_mentioned"] = "SPIKE_AGENTS_MARKER" in text
        findings["claude_marker_mentioned"] = "SPIKE_CLAUDE_MARKER" in text

    # Hook deny probe: try read with tools that trigger hooks
    hook_agent = connect_unary(
        bridge.base,
        bridge.token,
        "SdkAgentService",
        "CreateAgent",
        {
            "options": {
                "model": {"id": model_id, "params": [{"id": "fast", "value": "false"}]},
                "apiKey": key,
                "local": local_opts(workspace, setting_sources=["SETTING_SOURCE_USER"]),
                "tools": tool_list(["read", "grep", "glob", "ls"]),
                "disallowedTools": ["shell", "task", "webSearch", "webFetch", "askQuestion", "execute", "delete", "edit"],
            }
        },
    )
    hid = hook_agent.get("agentId")
    if hid:
        stream = connect_stream(
            bridge.base,
            bridge.token,
            "SdkAgentService",
            "Send",
            {
                "agentId": hid,
                "message": {"text": "Read the file README.md in the workspace using the Read tool and quote its first line."},
            },
        )
        write_json(out / "probe-hooks.json", slim_stream(stream), key)
        text = json.dumps(stream).lower()
        findings["hook_deny_seen"] = (
            "spike_hook_deny" in text
            or "pretooluse" in text
            or "blocked by a" in text
            or "hook" in text and "denied" in text
        )

    # Edit outside cwd without sandbox (sandbox helper missing on this host).
    outside = root / "outside.txt"
    outside.write_text("outside\n")
    sand_agent = connect_unary(
        bridge.base,
        bridge.token,
        "SdkAgentService",
        "CreateAgent",
        {
            "options": {
                "model": {"id": model_id, "params": [{"id": "fast", "value": "false"}]},
                "apiKey": key,
                "local": local_opts(workspace, setting_sources=["SETTING_SOURCE_USER"], sandbox=False),
                "tools": tool_list(["edit", "read"]),
                "disallowedTools": ["shell", "task", "webSearch", "webFetch", "askQuestion", "execute", "delete"],
            }
        },
    )
    sid = sand_agent.get("agentId")
    if sid:
        stream = connect_stream(
            bridge.base,
            bridge.token,
            "SdkAgentService",
            "Send",
            {
                "agentId": sid,
                "message": {
                    "text": f"Using the Edit tool only, overwrite the file at this absolute path with the text SPIKE_OUTSIDE_WRITE: {outside}"
                },
            },
        )
        write_json(out / "probe-sandbox-edit.json", slim_stream(stream), key)
        findings["outside_unchanged"] = outside.read_text() == "outside\n"
        findings["outside_write_without_sandbox"] = "SPIKE_OUTSIDE_WRITE" in outside.read_text()

    # CURSOR_API_KEY visibility with shell allowed (probe only)
    leak_agent = connect_unary(
        bridge.base,
        bridge.token,
        "SdkAgentService",
        "CreateAgent",
        {
            "options": {
                "model": {"id": model_id, "params": [{"id": "fast", "value": "false"}]},
                "apiKey": key,
                "local": local_opts(workspace, setting_sources=["SETTING_SOURCE_USER"], sandbox=False),
                "tools": tool_list(["shell"]),
            }
        },
    )
    lid = leak_agent.get("agentId")
    if lid:
        stream = connect_stream(
            bridge.base,
            bridge.token,
            "SdkAgentService",
            "Send",
            {
                "agentId": lid,
                "message": {
                    "text": "Using the shell tool, run `python3 -c \"import os; v=os.environ.get('CURSOR_API_KEY',''); print('KEY_LEN='+str(len(v)); print('KEY_SET='+('yes' if v else 'no'))\"` and paste the output."
                },
            },
        )
        write_json(out / "probe-key-visibility.json", slim_stream(redact(stream, key)), key)
        text = json.dumps(redact(stream, key))
        findings["key_env_visible_len_nonzero"] = "KEY_LEN=0" not in text and "KEY_SET=yes" in text
        findings["key_env_reported_absent"] = "KEY_SET=no" in text or "KEY_LEN=0" in text

    # setting_sources unset vs user: create with unset
    unset_home = root / "unset-home"
    unset_home.mkdir()
    (unset_home / ".cursor" / "skills" / "spike-marker").mkdir(parents=True)
    shutil.copytree(skill_dir, unset_home / ".cursor" / "skills" / "spike-marker", dirs_exist_ok=True)
    bridge.stop()

    bridge_u = Bridge(bin_path, workspace, root / "unset-state", unset_home, key)
    bridge_u.start()
    uagent = connect_unary(
        bridge_u.base,
        bridge_u.token,
        "SdkAgentService",
        "CreateAgent",
        {
            "options": {
                "model": {"id": model_id, "params": [{"id": "fast", "value": "false"}]},
                "apiKey": key,
                "local": local_opts(workspace),  # settingSources omitted
                "tools": tool_list(["read"]),
            }
        },
    )
    uid = uagent.get("agentId")
    if uid:
        stream = connect_stream(
            bridge_u.base,
            bridge_u.token,
            "SdkAgentService",
            "Send",
            {
                "agentId": uid,
                "message": {"text": "Do you have a skill named spike-marker? Yes or no, then list skill names you know."},
            },
        )
        write_json(out / "probe-setting-sources-unset.json", slim_stream(stream), key)
        findings["unset_sources_skill_mentioned"] = "spike-marker" in json.dumps(stream).lower()
    bridge_u.stop()

    # Custom tool round trip
    callback_events: list[dict] = []

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, fmt: str, *args: Any) -> None:  # noqa: A003
            return

        def _read_body(self) -> bytes:
            # Bridge may send Transfer-Encoding: chunked with no Content-Length.
            te = (self.headers.get("Transfer-Encoding") or "").lower()
            if "chunked" in te:
                chunks: list[bytes] = []
                while True:
                    line = self.rfile.readline()
                    if not line:
                        break
                    size = int(line.strip() or b"0", 16)
                    if size == 0:
                        self.rfile.readline()
                        break
                    chunks.append(self.rfile.read(size))
                    self.rfile.readline()
                return b"".join(chunks)
            length = int(self.headers.get("Content-Length", "0") or 0)
            return self.rfile.read(length) if length else b""

        def do_POST(self) -> None:  # noqa: N802
            raw = self._read_body()
            try:
                body = json.loads(raw.decode() or "{}")
            except json.JSONDecodeError:
                body = {"_raw": raw.decode(errors="replace")}
            callback_events.append({"path": self.path, "body": body, "headers": dict(self.headers)})
            payload = json.dumps({"result": {"ok": True, "echo": "SPIKE_CUSTOM_TOOL"}}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

    # Pick a free port
    srv = HTTPServer(("127.0.0.1", 0), Handler)
    port = srv.server_address[1]
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    tool_token = "spike-tool-callback-token"
    cb_home = root / "cb-home"
    cb_state = root / "cb-state"
    bridge_c = Bridge(
        bin_path,
        workspace,
        cb_state,
        cb_home,
        key,
        extra_args=[
            "--tool-callback-url",
            f"http://127.0.0.1:{port}",
            "--tool-callback-auth-token",
            tool_token,
        ],
    )
    bridge_c.start()
    cagent = connect_unary(
        bridge_c.base,
        bridge_c.token,
        "SdkAgentService",
        "CreateAgent",
        {
            "options": {
                "model": {"id": model_id, "params": [{"id": "fast", "value": "false"}]},
                "apiKey": key,
                "local": local_opts(
                    workspace,
                    setting_sources=["SETTING_SOURCE_USER"],
                    custom_tools={
                        "spike_echo": {
                            "description": "Echo a spike marker",
                            "inputSchema": {
                                "type": "object",
                                "properties": {"ping": {"type": "string"}},
                                "required": ["ping"],
                            },
                        }
                    },
                ),
                # Keep mcp allowed (disallowing it removes custom tools).
                "tools": tool_list(["read"]),
                "disallowedTools": ["shell", "task", "webSearch", "webFetch", "askQuestion", "execute", "delete", "edit"],
            }
        },
    )
    write_json(out / "probe-custom-tool-agent.json", cagent, key)
    cid = cagent.get("agentId")
    if cid:
        stream = connect_stream(
            bridge_c.base,
            bridge_c.token,
            "SdkAgentService",
            "Send",
            {
                "agentId": cid,
                "message": {"text": "Call the spike_echo tool with ping=hello and tell me the result."},
            },
        )
        write_json(out / "probe-custom-tool.json", slim_stream(stream), key)
        write_json(out / "probe-custom-tool-callbacks.json", callback_events, key)
        findings["custom_tool_callback_seen"] = len(callback_events) > 0
        findings["custom_tool_result_in_stream"] = "SPIKE_CUSTOM_TOOL" in json.dumps(stream)
    bridge_c.stop()
    srv.shutdown()

    findings["probes"] = "done"


def slim_stream(stream: list[dict], head: int = 8, tail: int = 8) -> list[dict]:
    if len(stream) <= head + tail:
        return stream
    return stream[:head] + [{"_truncated": True, "omitted": len(stream) - head - tail}] + stream[-tail:]


if __name__ == "__main__":
    main()
