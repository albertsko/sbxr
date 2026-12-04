"""Execute the classified quickstart fences against a private release install."""

import json
import os
from pathlib import Path
import re
import secrets
import signal
import socket
import subprocess
import sys
import time


REQUIRED = {
    "init": "foreground", "doctor": "foreground", "create": "foreground",
    "context": "foreground", "environment": "foreground", "inspect": "foreground",
    "nginx": "background", "loopback": "second-terminal", "deny": "expected-denial",
    "denied": "foreground", "preview": "foreground", "allow": "foreground",
    "retry": "foreground", "credential": "foreground", "remove-interactive": "alternative",
    "remove": "foreground",
}
DOMAIN = "https.e2e.sbxr.test"


def require(ok, message):
    if not ok:
        raise ValueError(message)


def parse(doc):
    steps = {}
    pending = None
    lines = iter(doc.splitlines(keepends=True))
    for line in lines:
        text = line.strip()
        if text.startswith("<!-- quickstart:"):
            match = re.fullmatch(r"<!-- quickstart: ([\w-]+) ([\w-]+) -->", text)
            require(match and not pending, "invalid or duplicate fence metadata")
            pending = match.groups()
        elif text.startswith(("```", "~~~")):
            body = []
            for line in lines:
                if line.strip() == text[:3]:
                    break
                body.append(line)
            else:
                raise ValueError("unterminated fence")
            if text == "```text" and not pending:
                continue
            require(text == "```sh" and pending and "".join(body).strip(), "unclassified or empty fence")
            name, mode = pending
            require(name not in steps and REQUIRED.get(name) == mode, f"unexpected classification: {pending}")
            steps[name] = "".join(body)
            pending = None
        elif pending and text:
            raise ValueError("metadata must immediately precede a fence")
    require(not pending and list(steps) == list(REQUIRED), "required steps missing or out of order")
    return steps


def records(obj):
    if isinstance(obj, list):
        for item in obj:
            yield from records(item)
    if isinstance(obj, dict):
        yield obj
        for item in obj.values():
            yield from records(item)


def wait_launchd(service, binary, timeout=10):
    deadline = time.monotonic() + timeout
    while True:
        state = service()
        lines = {line.strip() for line in state.stdout.splitlines()}
        programs = {line for line in lines if line.startswith("program = ")}
        if programs:
            require(programs == {"program = " + str(binary)}, "unexpected daemon executable")
        if programs and state.returncode == 0 and "state = running" in lines:
            return
        if time.monotonic() >= deadline:
            raise ValueError("release launchd service not running before deadline")
        time.sleep(0.1)


def denial_summary(record, domain):
    """Describe one denial with allowlisted fields and no raw names beyond the fixture domain."""
    name = str(record.get("name") or "").rstrip(".")
    if name == domain:
        kind = "domain"
    elif name.startswith(domain + "."):
        kind = "domain+suffix"
    elif name:
        kind = "other-name"
    else:
        kind = "no-name"
    return (f"denied: id={record['id']} name={kind} reason={record.get('reason')} "
            f"name_source={record.get('name_source')} has_dst={bool(record.get('dst'))}")


def link_systemd_socket(private_runtime, manager_runtime):
    # systemctl 259 uses this socket even when DBUS_SESSION_BUS_ADDRESS is set.
    link = private_runtime / "systemd/private"
    link.parent.mkdir(mode=0o700)
    link.symlink_to(manager_runtime / "systemd/private")
    return link


def run(mirror, dns):
    steps = parse(Path("../docs/quickstart.md").read_text())
    prefix = Path(os.environ["QUICKSTART_PREFIX"])
    ip = mirror.split(":")[0]
    token = secrets.token_hex(24)
    transcript = []
    env = {"PATH": f"{prefix}/bin:{os.environ['PATH']}", "LC_ALL": "C", "NO_COLOR": "1"}
    for key, folder in {"HOME": "h", "XDG_CONFIG_HOME": "c", "XDG_CACHE_HOME": "k",
                        "XDG_RUNTIME_DIR": "r", "XDG_STATE_HOME": "s", "DOCKER_CONFIG": "d"}.items():
        path = prefix / folder
        path.mkdir(mode=0o700)
        env[key] = str(path)
    # Avoid the Docker client's automatic macOS credential-helper discovery.
    (prefix / "d/config.json").write_text('{"auths":{"unused.invalid":{}}}')
    cfg = prefix / "c/sbxr"
    host = cfg / "hosts/dev.yaml"
    cfg.mkdir()
    (cfg / "config.yaml").write_text(f'version: 1\ndns:\n  upstreams:\n    - "{dns}"\n')
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    env.update(HELLO_IMAGE=mirror + "/library/hello-world:latest",
               NGINX_IMAGE=mirror + "/library/nginx:1.28-alpine",
               CURL_IMAGE=mirror + "/curlimages/curl:8.17.0-quickstart",
               HTTP_PORT=str(port), HTTPS_URL=f"https://{DOMAIN}/",
               CURL_CA="/quickstart-ca.pem")

    def command(args, check=True, **kwargs):
        with subprocess.Popen(args, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              text=True, start_new_session=True, **kwargs) as child:
            try:
                stdout, stderr = child.communicate(timeout=120)
            except BaseException:
                try:
                    os.killpg(child.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                child.communicate()
                raise
            result = subprocess.CompletedProcess(args, child.returncode, stdout, stderr)
        transcript.append(f"{Path(args[0]).name}: exit={result.returncode} "
                          f"stdout_bytes={len(result.stdout)} stderr_bytes={len(result.stderr)}")
        require(token not in result.stdout + result.stderr, "credential leaked in command output")
        if check and result.returncode:
            raise RuntimeError(f"{args[0]} failed ({result.returncode}): {result.stderr[-2048:]}")
        return result

    def service():
        if sys.platform == "darwin":
            return command(["launchctl", "print", f"gui/{os.getuid()}/dev.sbxr.daemon"], False)
        return command(["systemctl", "--user", "show", "-p", "LoadState", "sbxr.service"], False)

    def require_absent(message):
        result = service()
        if sys.platform == "darwin":
            require(result.returncode != 0 and "Could not find service" in result.stderr, message)
        else:
            require(result.stdout.strip() == "LoadState=not-found",
                    f"{message}: systemctl exit={result.returncode} "
                    f"LoadState output={result.stdout.strip()!r} stderr={result.stderr[-2048:].strip()!r}")

    def rules():
        data = json.loads(command(["sbxr", "egress", "list", "--host", "dev", "--json"]).stdout)
        return {(r["verdict"], r["rule"]) for r in records(data) if "verdict" in r and "rule" in r}

    cleanup_errors = []

    def cleanup(fn):
        try:
            fn()
        except Exception as err:
            cleanup_errors.append(str(err))

    if sys.platform == "linux":
        runtime = Path(os.environ["XDG_RUNTIME_DIR"])
        env["DBUS_SESSION_BUS_ADDRESS"] = os.environ.get("DBUS_SESSION_BUS_ADDRESS", f"unix:path={runtime}/bus")
        manager_socket = link_systemd_socket(Path(env["XDG_RUNTIME_DIR"]), runtime)
    require_absent("need an unused, reachable real user service manager")
    baseline = command(["docker", "context", "show"]).stdout
    owned = created = initialized = False
    nginx = None
    try:
        if sys.platform == "linux":
            unit = runtime / "systemd/user/sbxr.service"
            unit.parent.mkdir(parents=True, exist_ok=True)
            unit.symlink_to(prefix / "c/systemd/user/sbxr.service")
            owned = True
        for name, body in steps.items():
            if REQUIRED[name] == "alternative":
                continue
            print(f"quickstart: {name}", flush=True)
            transcript.append(f"step={name}")
            if name == "create":
                host.parent.mkdir(exist_ok=True)
                host.write_text(f"version: 1\nca_key_store: file\nregistry_mirrors:\n"
                                f"  - http://{mirror}\negress:\n  allow:\n    - {ip}/32\n"
                                f"ports:\n  allow:\n    - {port}\n")
                created = True
            if name == "nginx":
                nginx = subprocess.Popen(["sh", "-eu", "-c", body], env=env, start_new_session=True,
                                         stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                deadline = time.monotonic() + 90
                while time.monotonic() < deadline and nginx.poll() is None:
                    response = command(["curl", "-fsS", "--max-time", "1", f"http://127.0.0.1:{port}/"], False)
                    if response.returncode == 0 and "Welcome to nginx!" in response.stdout:
                        break
                    time.sleep(0.2)
                else:
                    raise RuntimeError("nginx did not become ready")
                continue
            if name == "deny":
                command(["docker", "--context", "sbxr-dev", "pull", env["CURL_IMAGE"]])
                command(["sbxr", "egress", "remove", ip + "/32"])
            if name == "preview":
                original = host.read_bytes()
                previous_rules = rules()
            if name == "credential":
                env["EXAMPLE_TOKEN"] = token
            if name == "init":
                initialized = True
            result = command(["sh", "-eu", "-c", body], name != "deny")
            if name == "init":
                if sys.platform == "darwin":
                    wait_launchd(service, prefix / "bin/sbxr")
                else:
                    state = command(["systemctl", "--user", "show", "-p", "ExecStart", "-p", "ActiveState",
                                     "sbxr.service"])
                    require(str(prefix / "bin/sbxr") in state.stdout and "ActiveState=active" in state.stdout,
                            "release systemd service not running")
            elif name == "create" and sys.platform == "linux":
                command(["sbxr", "host", "stop", "dev"])
                info = command(["docker", "--context", "sbxr-dev", "info", "--format", "{{.ServerVersion}}"])
                require(info.stdout.strip(), "cold docker info did not return a server version")
            elif name in ("environment", "context"):
                require("Hello from Docker!" in result.stdout, "hello-world did not run")
                if name == "environment":
                    require("sbxr-dev" in result.stdout.splitlines(), "sbxr env did not select the dev context")
                require(command(["docker", "context", "show"]).stdout == baseline, "Docker current context changed")
            elif name == "loopback":
                require("Welcome to nginx!" in result.stdout, "second terminal did not reach nginx")
                command(["docker", "--context", "sbxr-dev", "stop", "quickstart-nginx"])
                require(nginx.wait(timeout=15) == 0, "nginx command failed")
                nginx = None
            elif name == "deny":
                require(0 < result.returncode < 125, "expected a failed HTTPS request, not a Docker CLI error")
            elif name == "denied":
                require(any(r.get("host") == "dev" and r.get("name", "").rstrip(".") == DOMAIN and
                            r.get("reason") == "default_deny" and r.get("name_source") == "dns"
                            for r in records(json.loads(result.stdout))), "missing exact policy denial")
            elif name == "preview":
                unchanged = original == host.read_bytes()
                policy_unchanged = rules() == previous_rules
                # The documented command's own status line names the selected rule exactly.
                status = (result.stdout.splitlines() or [""])[0]
                exact = status.startswith("Would allow rule ") and f' rule "{DOMAIN}" ' in status
                suffixed = f' rule "{DOMAIN}.' in status
                if not (unchanged and policy_unchanged and exact):
                    # Allowlisted policy metadata only: never copy command output, diffs or config contents.
                    transcript.append(f"preview: host_file_unchanged={unchanged} policy_unchanged={policy_unchanged} "
                                      f"selected_is_domain={exact} "
                                      f"selected_has_domain_suffix={suffixed}")
                    denied = json.loads(command(["sbxr", "egress", "denied", "--json"], False).stdout or "[]")
                    recent = sorted((r for r in records(denied) if "reason" in r and isinstance(r.get("id"), int)),
                                    key=lambda r: r["id"])[-8:]
                    transcript.extend(denial_summary(r, DOMAIN) for r in recent)
                require(unchanged and exact, "incorrect or mutating preview")
                require(policy_unchanged, "preview changed effective policy")
            elif name == "allow":
                require(("allow", DOMAIN) not in previous_rules and rules() == previous_rules | {("allow", DOMAIN)},
                        "allow did not add exactly one narrow effective rule")
            elif name == "retry":
                require(result.stdout.strip() == "sbxr-e2e-https-ok", "HTTPS retry missed fixture")
            elif name == "credential":
                del env["EXAMPLE_TOKEN"]
                # The documented template must render without stray braces around the secret.
                require(re.search(r"\|\s*Authorization\s*\|\s*Bearer <secret>\s*\|", result.stdout),
                        "cred test did not show the documented header shape")
                logs = list((prefix / "s").rglob("*.log*"))
                require(any(p.name == "audit.log" for p in logs), "missing audit evidence")
                for path in logs:
                    if path.is_file():
                        require(token.encode() not in path.read_bytes(), "credential leaked in logs")
            elif name == "remove":
                created = False
                require(not host.exists(), "host configuration survived removal")
                contexts = command(["docker", "context", "ls", "--format", "{{.Name}}"]).stdout.splitlines()
                require("sbxr-dev" not in contexts, "Docker context survived removal")
    finally:
        failed = sys.exc_info()[0] is not None
        if failed:
            def summarize_logs():
                for path in sorted((prefix / "s").rglob("*.log*")):
                    if path.is_file():
                        data = path.read_bytes()
                        transcript.append(f"{path.name}: bytes={len(data)} lines={len(data.splitlines())} "
                                          f"synthetic_secret_present={token.encode() in data}")
            cleanup(summarize_logs)
        if nginx:
            cleanup(lambda: command(["docker", "--context", "sbxr-dev", "stop", "quickstart-nginx"]))
            if nginx.poll() is None:
                cleanup(lambda: os.killpg(nginx.pid, signal.SIGTERM))
            cleanup(lambda: nginx.wait(timeout=10))
        if created:
            cleanup(lambda: command(["sbxr", "host", "remove", "dev", "--yes"]))
        if initialized:
            cleanup(lambda: command(["sbxr", "daemon", "uninstall", "--yes"]))
            cleanup(lambda: require_absent("user service survived uninstall"))
        if owned:
            cleanup(unit.unlink)
            cleanup(lambda: command(["systemctl", "--user", "daemon-reload"]))
        if sys.platform == "linux":
            cleanup(manager_socket.unlink)
        def check_cleanup():
            ps = command(["ps", "-axo", "command="]).stdout.splitlines()
            require(not any(str(prefix / "bin/sbxr") in line for line in ps), "release process survived cleanup")
            require(not any(p.is_socket() for tree in ("h", "r") for p in (prefix / tree).rglob("*")),
                    "private runtime socket survived cleanup")
            with socket.socket() as sock:
                require(sock.connect_ex(("127.0.0.1", port)) != 0, "published port survived cleanup")
        cleanup(check_cleanup)
        if cleanup_errors or failed:
            # Allowlist diagnostics instead of copying raw process environments, audit events or daemon logs.
            def save_log():
                evidence = Path("../artifacts/quickstart")
                evidence.mkdir(parents=True, exist_ok=True)
                path = evidence / f"failure-{os.getpid()}.log"
                path.write_text("\n".join(transcript) + "\n")
                print(f"Sanitized failure log: {path.resolve()}", file=sys.stderr)
            cleanup(save_log)
        if cleanup_errors:
            print("cleanup: " + "; ".join(cleanup_errors), file=sys.stderr)
            if not failed:
                raise RuntimeError("quickstart cleanup failed")


if __name__ == "__main__":
    def terminate(signum, _frame):
        raise SystemExit(128 + signum)
    signal.signal(signal.SIGTERM, terminate)
    run(*sys.argv[1:])
