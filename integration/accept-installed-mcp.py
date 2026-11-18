r"""Windows acceptance for an installed EnvDock.exe (Python 3.10+, stdlib only).

From PowerShell (same Windows user as EnvDock, no elevation needed):
  $exe = Join-Path $env:LOCALAPPDATA 'Programs\EnvDock\EnvDock.exe'
  $data = Join-Path $env:TEMP ('envdock-mcp-accept-' + [guid]::NewGuid().ToString('N'))
  # In a dedicated PowerShell session, the operator/main thread starts only
  # the isolated desktop; wait for its tray before running the script.
  $env:ENVDOCK_DATA_DIR = $data
  $isolatedHost = Start-Process -FilePath $exe -PassThru
  python -I -X utf8 integration/accept-installed-mcp.py --exe "$exe" --data-dir "$data"

Use a fresh data directory per run, not a copy of an existing profile. The
script launches only EnvDock.exe mcp, never the desktop host or another program.
It verifies real MCP config CRUD/batch and audit, one temporary HKCU Environment
value, and detection without registration or service control. It sends start
only for a known-absent random ID; registered-instance lifecycle is tested
separately with a disposable process, not against an installed service here.
Exit 0 means every check passed. The operator closes only the isolated desktop
and disposes of its data directory after inspecting the result.
"""

import argparse
from contextlib import closing
import json
import os
from pathlib import Path
import queue
import re
import sqlite3
import subprocess
import sys
import threading
from uuid import uuid4


class AcceptanceError(Exception):
    pass


def require(condition, message):
    if not condition:
        raise AcceptanceError(message)


class MCP:
    def __init__(self, exe, data_dir, timeout):
        self.exe = exe
        self.data_dir = data_dir
        self.timeout = timeout
        self.responses = queue.SimpleQueue()
        self.request_id = 0

    def __enter__(self):
        env = dict(os.environ, ENVDOCK_DATA_DIR=str(self.data_dir))
        self.process = subprocess.Popen(
            [str(self.exe), "mcp"], env=env, stdin=subprocess.PIPE,
            stdout=subprocess.PIPE, creationflags=subprocess.CREATE_NO_WINDOW,
        )
        self.reader = threading.Thread(target=self.read_stdout, daemon=True)
        self.reader.start()
        return self

    def read_stdout(self):
        try:
            while line := self.process.stdout.readline((2 << 20) + 1):
                require(len(line) <= 2 << 20 and line.endswith(b"\n"),
                        "Invalid MCP stdout frame")
                self.responses.put(json.loads(line.decode("utf-8")))
        except (OSError, ValueError, AcceptanceError) as error:
            self.responses.put(error)
        finally:
            self.responses.put(EOFError())

    def __exit__(self, error_type, _error, _traceback):
        try:
            try:
                self.process.stdin.close()
            except BrokenPipeError:
                pass
            try:
                code = self.process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                self.process.kill()
                self.process.wait(timeout=5)
                if error_type is None:
                    raise AcceptanceError("MCP proxy did not exit on stdin EOF") from None
            else:
                if error_type is None:
                    require(code == 0, f"MCP proxy exited with code {code}")
        finally:
            self.reader.join(timeout=5)
            self.process.stdout.close()

    def send(self, message):
        self.process.stdin.write(json.dumps(dict(message, jsonrpc="2.0")).encode("utf-8") + b"\n")
        self.process.stdin.flush()

    def rpc(self, method, params):
        self.request_id += 1
        request_id = self.request_id
        self.send({"id": request_id, "method": method, "params": params})
        try:
            response = self.responses.get(timeout=self.timeout)
        except queue.Empty:
            raise AcceptanceError(f"{method}: no response within {self.timeout}s") from None
        if isinstance(response, Exception):
            raise AcceptanceError(f"{method}: MCP stdout closed or invalid ({type(response).__name__}); "
                                  "check that the isolated desktop is running with the same ENVDOCK_DATA_DIR")
        require(isinstance(response, dict) and response.get("jsonrpc") == "2.0"
                and response.get("id") == request_id, f"{method}: unexpected JSON-RPC envelope")
        if "error" in response:
            error = response["error"]
            code = error.get("code") if isinstance(error, dict) else None
            raise AcceptanceError(f"{method}: JSON-RPC error code {code}")
        require(isinstance(response.get("result"), dict), f"{method}: result object missing")
        return response["result"]

    def initialize(self):
        version = "2025-11-25"
        result = self.rpc("initialize", {"protocolVersion": version, "capabilities": {},
                                          "clientInfo": {"name": "envdock-installed-acceptance", "version": "1"}})
        require(result.get("protocolVersion") == version and result.get("serverInfo", {}).get("name") == "EnvDock"
                and isinstance(result.get("capabilities", {}).get("tools"), dict),
                "initialize: incorrect EnvDock identity, version or capabilities")
        self.send({"method": "notifications/initialized"})

    def check_tools(self):
        result = self.rpc("tools/list", {})
        tools = result["tools"]
        names = {tool["name"]: tool["inputSchema"] for tool in tools}
        expected = {"config_list", "config_get", "config_save", "config_batch", "config_delete",
                    "env_list", "env_save", "env_delete", "middleware_detect", "middleware_list",
                    "middleware_control"}
        require(len(names) == len(tools) and expected <= names.keys(),
                f"tools/list: duplicates or missing tools {sorted(expected - names.keys())}")
        for name in expected:
            require(names[name].get("type") == "object", f"tools/list: invalid schema for {name}")

    def tool(self, tool_name, /, *, fails=False, **kwargs):
        result = self.rpc("tools/call", {"name": tool_name, "arguments": kwargs})
        require(result.get("isError", False) is fails,
                f"{tool_name}: expected {'tool error' if fails else 'success'}")
        content = result.get("content")
        require(isinstance(content, list) and len(content) == 1 and content[0].get("type") == "text",
                f"{tool_name}: unexpected tool result format")
        if not fails:
            return json.loads(content[0]["text"])


def check_configs(mcp, marker, fake_password):
    base = dict(name=marker + "-A", type="web", environment="initial", address="https://example.invalid/",
                username="fixture-user", note="initial note")
    first = mcp.tool("config_save", **base, password=fake_password)
    second = mcp.tool("config_save", **dict(base, name=marker + "-B"))
    ids = [first["id"], second["id"]]
    require(len(set(ids)) == 2 and all(re.fullmatch(r"[0-9a-f]{32}", i) for i in ids),
            "config_save: expected distinct generated IDs")
    require(first.get("hasSecret") is True and "password" not in first and second.get("hasSecret") is False,
            "config_save: wrong secret metadata or plaintext returned")
    listed = mcp.tool("config_list", query=marker)["items"]
    require(len(listed) == 2 and {row["id"] for row in listed} == set(ids)
            and all("password" not in row for row in listed),
            "config_list: test config missing or password present in list")
    read = mcp.tool("config_get", id=ids[0])
    require(read["id"] == ids[0] and read["password"] == fake_password
            and all(read.get(k) == v for k, v in base.items()), "config_get: config or fixture secret mismatch")

    changed = dict(base, id=ids[0], note="updated note", environment="updated")
    mcp.tool("config_save", **changed)
    read = mcp.tool("config_get", id=ids[0])
    require(all(read.get(k) == v for k, v in changed.items()) and read["password"] == fake_password,
            "config_save: update did not persist or erased the omitted password")
    mcp.tool("config_batch", ids=ids, environment="batch-updated")
    for config_id in ids:
        read = mcp.tool("config_get", id=config_id)
        require(read["environment"] == "batch-updated", "config_batch: environment not updated for both entries")
        if config_id == ids[0]:
            require(read.get("password") == fake_password, "config_batch: password not preserved")
    mcp.tool("config_delete", ids=ids)
    require(mcp.tool("config_list", query=marker)["items"] == [], "config_delete: config remains in search")
    for config_id in ids:
        mcp.tool("config_get", id=config_id, fails=True)
    return ids


def registry_value(name):
    import winreg

    try:
        with winreg.OpenKey(winreg.HKEY_CURRENT_USER, "Environment") as key:
            return winreg.QueryValueEx(key, name)[0]
    except FileNotFoundError:
        return None


def check_environment(mcp, name, values):
    require(registry_value(name) is None and mcp.tool("env_list", scope="user", query=name)["items"] == [],
            "env_list: generated name is already in use")
    for value in values:
        mcp.tool("env_save", scope="user", name=name, value=value)
        found = mcp.tool("env_list", scope="user", query=name.lower())["items"]
        require(len(found) == 1 and found[0]["Name"] == name and found[0]["Scope"] == "user"
                and found[0]["Value"] == value and registry_value(name) == value,
                "env_save/env_list: search result or HKCU value mismatch")
    mcp.tool("env_delete", scope="user", names=[name])
    require(registry_value(name) is None and mcp.tool("env_list", scope="user", query=name)["items"] == [],
            "env_delete: test variable still exists")


def check_detection(mcp, db):
    def count_registrations():
        return db.execute("SELECT count(*) FROM records WHERE kind = 'middleware'").fetchone()[0]

    require(count_registrations() == 0 and mcp.tool("middleware_list")["items"] == [],
            "middleware_list: isolated registry must be empty")
    detected = mcp.tool("middleware_detect")
    items = detected["items"]
    require(isinstance(items, list) and all(row.get("id") and row.get("kind") for row in items),
            "middleware_detect: invalid candidates")
    require(mcp.tool("middleware_list")["items"] == [] and count_registrations() == 0,
            "middleware_detect: detection must not register any candidates")
    missing_id = uuid4().hex
    mcp.tool("middleware_control", ids=[missing_id], operation="start", fails=True)
    require(count_registrations() == 0, "middleware_control: unexpected registration")
    suffix = " (partial scan reported)" if detected.get("warning") else ""
    print(f"PASS read-only detection: {len(items)} candidates{suffix}; unregistered start rejected", flush=True)


def verify_audit(db, config_ids, canaries):
    rows = db.execute("SELECT action, kind, target_id, result, details FROM audit_log ORDER BY id").fetchall()
    first, second = config_ids
    ok, failure = "OK", "失败"
    expected = [
        ("config_list", "", ok, {}),  # read-only target verification before writes
        ("config_save", "", ok, {"password": "[已脱敏]"}),
        ("config_save", "", ok, {}), ("config_list", "", ok, {}), ("config_get", first, ok, {}),
        ("config_save", first, ok, {}), ("config_get", first, ok, {}),
        ("config_batch", "", ok, {"idsCount": "2"}),
        ("config_get", first, ok, {}), ("config_get", second, ok, {}),
        ("config_delete", "", ok, {"idsCount": "2"}), ("config_list", "", ok, {}),
        ("config_get", first, failure, {}), ("config_get", second, failure, {}),
        ("env_list", "", ok, {"scope": "user"}),
        ("env_save", "", ok, {"scope": "user", "value": "[已脱敏]"}),
        ("env_list", "", ok, {"scope": "user"}),
        ("env_save", "", ok, {"scope": "user", "value": "[已脱敏]"}),
        ("env_list", "", ok, {"scope": "user"}),
        ("env_delete", "", ok, {"scope": "user", "namesCount": "1"}),
        ("env_list", "", ok, {"scope": "user"}),
        ("middleware_list", "", ok, {}), ("middleware_detect", "", ok, {}),
        ("middleware_list", "", ok, {}),
        ("middleware_control", "", failure, {"operation": "start", "idsCount": "1"}),
    ]
    require(len(rows) == len(expected), f"audit: expected {len(expected)} entries, found {len(rows)}")
    for (action, kind, target, result, raw), (name, expect_target, status, fields) in zip(rows, expected):
        require((action, kind, target, result) == (name, "mcp", expect_target, status),
                f"audit: wrong action, target or outcome for {name}")
        require(all(secret not in raw.decode("utf-8") for secret in canaries), f"audit: {name} contains a canary")
        fields_seen = json.loads(raw)
        require(all(fields_seen.get(k) == v for k, v in fields.items()), f"audit: {name} has wrong details")
    print(f"PASS SQLite audit: {len(rows)} calls, including failures, targets, counts and redaction", flush=True)


def run(args):
    require(sys.platform == "win32", "Windows is required")
    require(args.exe.is_absolute() and args.data_dir.is_absolute(), "--exe and --data-dir must be absolute paths")
    exe, data = args.exe.resolve(strict=True), args.data_dir.resolve(strict=True)
    require(exe.name.lower() == "envdock.exe" and exe.is_file(), "--exe must point to the installed EnvDock.exe")
    local = os.environ.get("LOCALAPPDATA")
    require(local, "LOCALAPPDATA is required to exclude the real EnvDock profile")
    real = (Path(local) / "EnvDock" / "Data").resolve()
    require(data.is_dir() and data != real and real not in data.parents and data not in real.parents,
            "--data-dir must be separate from the default EnvDock data directory")
    db_file = data / "envdock.db"
    require(db_file.is_file() and db_file.resolve() == db_file,
            "No regular isolated envdock.db found: start the isolated desktop first")
    real_db = real / "envdock.db"
    require(not real_db.exists() or not db_file.samefile(real_db), "Isolated database aliases the default database")

    marker = uuid4().hex
    env_name = f"ENVDOCK_ACCEPT_{marker.upper()}"
    password = f"fixture-not-a-real-password-{marker}"
    values = [f"fixture-env-value-{marker}-1", f"fixture-env-value-{marker}-2"]
    require(registry_value(env_name) is None, f"Generated user variable already exists: {env_name}")
    print(f"Isolated data: {data}\nTemporary HKCU value name: {env_name}", flush=True)
    with closing(sqlite3.connect(db_file.as_uri() + "?mode=ro", uri=True)) as db:
        require(db.execute("SELECT count(*) FROM records").fetchone()[0] == 0
                and db.execute("SELECT count(*) FROM audit_log").fetchone()[0] == 0,
                "Use a fresh isolated EnvDock data directory (records or audit history already exist)")
        try:
            with MCP(exe, data, args.timeout) as mcp:
                mcp.initialize()
                mcp.check_tools()
                require(mcp.tool("config_list", query=marker)["items"] == [], "Initial config search is not empty")
                require(db.execute("SELECT action, kind, result FROM audit_log").fetchall() ==
                        [("config_list", "mcp", "OK")], "MCP target did not audit into the designated isolated database")
                print("PASS installed MCP proxy: JSON-RPC initialize, tools/list and isolated DB binding", flush=True)
                ids = check_configs(mcp, marker, password)
                print("PASS config: add, find, get, update, batch edit and batch delete", flush=True)
                check_environment(mcp, env_name, values)
                print("PASS user environment: add, find, update, delete and HKCU read-back", flush=True)
                check_detection(mcp, db)
            verify_audit(db, ids, [password, *values])
        finally:
            remaining = registry_value(env_name)
            if remaining in values:
                # A write can have succeeded even when its RPC reply failed. Use
                # a fresh proxy only after the first one has closed; no registry writes here.
                try:
                    with MCP(exe, data, args.timeout) as cleanup:
                        cleanup.initialize()
                        cleanup.tool("env_delete", scope="user", names=[env_name])
                except (AcceptanceError, OSError, ValueError, subprocess.TimeoutExpired):
                    pass  # Read back the exact value below to decide whether manual cleanup is needed.
            if registry_value(env_name) is not None:
                raise AcceptanceError(f"Temporary HKCU Environment value remains: {env_name}; inspect and remove manually")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--exe", required=True, type=Path, help="absolute path to the installed EnvDock.exe")
    parser.add_argument("--data-dir", required=True, type=Path, help="absolute ENVDOCK_DATA_DIR of the fresh running host")
    parser.add_argument("--timeout", type=int, choices=range(1, 121), metavar="SECONDS", default=30,
                        help="per-request timeout (1–120 seconds, default: 30)")
    try:
        run(parser.parse_args())
    except (AcceptanceError, OSError, ValueError, KeyError, TypeError, AttributeError, sqlite3.Error,
            subprocess.TimeoutExpired) as error:
        print(f"FAIL {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
