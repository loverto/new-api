"""Synthetic Linux runner only: old master -> temporary worker -> new master -> rollback."""

import concurrent.futures
import contextlib
import http.client
import http.server
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import tempfile
import threading
import time


OLD = "v1.0.0-rc.53"
NEW = OLD + "-siwc.289f831ac30d"
CANDIDATE = f"new-api-siwc:{NEW}-amd64"
IMAGES = {
    "old": "calciumion/new-api@sha256:23e75ce025da34f2cbb9e5f232fb5ee8db511e01d9ccc600771cf9e2e53cec3f",
    "pg": "postgres@sha256:cb8c53f99ac70c123639a8b2700689866853d50bd8669c65dbdd4a834c7a19bf",
    "cache": "redis@sha256:fb203e9d513a16f6ac069fe15b907afefd760ce513aaf7371171d148be0ebc82",
    "nginx": "nginx@sha256:61e01287e546aac28a3f56839c136b31f590273f3b41187a36f46f6a03bbfe22",
}
NETWORK = "test-" + secrets.token_hex(8)
MODEL = "gpt-4o-mini"
CONTAINERS = []
RELEASE = threading.Event()
STARTED = threading.Event()
CALLS = []


def check(ok, stage):
    if not ok:
        raise RuntimeError(stage)


def docker(*args, data=None, timeout=45, binary=False):
    # Never print docker arguments or server logs: even disposable passwords stay private.
    result = subprocess.run(["docker", *args], input=data, capture_output=True, timeout=timeout)
    check(result.returncode == 0, "Docker " + args[0] + " failed")
    return result.stdout if binary else result.stdout.decode().strip()


def launch(name, image, options=(), command=()):
    cid = docker("run", "-d", "--pull=never", "--name", NETWORK + "-" + name,
                 "--network", NETWORK, "--network-alias", name, *options, image, *command)
    CONTAINERS.append(cid)
    return cid


def addr(cid):
    net = json.loads(docker("inspect", "--format", "{{json .NetworkSettings.Networks}}", cid))
    check(list(net) == [NETWORK], "unexpected network")
    ip = net[NETWORK]["IPAddress"]
    check(ipaddress.ip_address(ip).is_private, "non-private address")
    return ip


def eventually(test, stage, seconds=25):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        try:
            if test():
                return
        except (OSError, http.client.HTTPException):
            pass
        time.sleep(0.25)
    raise RuntimeError("Timeout: " + stage)


class Upstream(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        if self.path != "/v1/responses":
            self.send_error(404)
            return
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        label = body["input"][0]["content"]
        if isinstance(label, list):
            label = label[0]["text"]
        CALLS.append(label)
        if label == "refund":
            self.send_response(400)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(b'{"error":{"type":"invalid_request_error","message":"fixture"}}')
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()

        def emit(kind, **fields):
            self.wfile.write(b"data: " + json.dumps(dict(type=kind, **fields)).encode() + b"\n\n")
            self.wfile.flush()

        base = dict(id="resp_fixture", object="response", created_at=1, model=MODEL)
        emit("response.created", response=dict(base, status="in_progress", output=[]))
        emit("response.output_text.delta", delta="first", item_id="msg_1", output_index=0, content_index=0)
        if label.startswith("hold-"):
            check(RELEASE.wait(25), "stream release")
        emit("response.output_text.delta", delta="last", item_id="msg_1", output_index=0, content_index=0)
        output = [dict(id="msg_1", type="message", role="assistant",
                       content=[dict(type="output_text", text="firstlast")])]
        emit("response.completed", response=dict(base, status="completed", output=output,
             usage=dict(input_tokens=200, output_tokens=100, total_tokens=300)))


def request(endpoint, path, method="GET", data=None, bearer=None, streaming=False):
    conn = http.client.HTTPConnection(*endpoint, timeout=30)
    try:
        headers = {"Content-Type": "application/json", "Connection": "close"}
        if bearer:
            headers["Authorization"] = "Bearer " + bearer
        conn.request(method, path, None if data is None else json.dumps(data).encode(), headers)
        res = conn.getresponse()
        if streaming:
            chunks = []
            for line in res:
                chunks.append(line)
                if b"response.output_text.delta" in line and b"first" in line:
                    STARTED.set()
            body = b"".join(chunks)
        else:
            body = res.read()
        return res.status, res.getheader("X-New-Api-Version"), body
    finally:
        conn.close()


def api(endpoint, path, bearer=None, data=None, method=None):
    code, _, content = request(endpoint, path, method or ("POST" if data is not None else "GET"), data, bearer)
    check(code == 200, f"{path}: HTTP {code}")
    result = json.loads(content)
    check(result.get("success"), f"{path} unsuccessful")
    return result.get("data")


def version(endpoint):
    return api(endpoint, "/api/status")["version"]


def stream(endpoint, key, label, expected):
    payload = dict(model=MODEL, input=[dict(role="user", content=label)], stream=True, store=False)
    code, build, content = request(endpoint, "/v1/responses", "POST", payload, key, True)
    check(build == expected, f"wrong backend for {label}")
    if label == "refund":
        check(code == 400, f"refund status {code}")
        return
    if code != 200:
        kind = json.loads(content).get("error", {}).get("code")
        if not isinstance(kind, str) or not re.fullmatch("[a-z_]{1,48}", kind):
            kind = "other"
        raise RuntimeError(f"{label} HTTP {code} ({kind}), fixture calls: {len(CALLS)}")
    events = [json.loads(x[5:]) for x in content.splitlines() if x.startswith(b"data: {")]
    check([e.get("delta") for e in events if e.get("type") == "response.output_text.delta"]
          == ["first", "last"], f"bad deltas on {label}")
    check(sum(e["type"] == "response.completed" for e in events) == 1, f"incomplete {label}")


def config(ip):
    return f"""
    proxy_buffering off;
    proxy_next_upstream off;
    proxy_read_timeout 1800s;
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    upstream by_name {{ server {ip}:3000; keepalive 16; }}
    server {{
        listen 8080;
        location = /fixture-hop {{ return 200 "{ip}"; }}
        location / {{ proxy_pass http://by_name; }}
        location = /v1/responses {{ proxy_pass http://{ip}:3000; }}
    }}
    server {{
        listen 8081;
        location = /fixture-hop {{ return 200 "{ip}"; }}
        location / {{ proxy_pass http://{ip}:3000; }}
    }}
    """


def dashboard(admin, session, build):
    check(api(admin, "/api/user/self", session)["username"] == "fixture", "session continuity")
    code, revision, html = request(admin, "/")
    check(code == 200 and revision == build, "dashboard entry")
    scripts = re.findall(rb'src="(/static/[\w./-]+\.js)"', html)
    check(scripts, "dashboard asset entry")
    code, _, asset = request(admin, scripts[-1].decode())
    check(code == 200 and len(asset) > 100 and not asset.lstrip().startswith(b"<"), "invalid JS chunk")


@contextlib.contextmanager
def observe(routes):
    stopped = threading.Event()
    samples = []

    def watch():
        while not stopped.is_set():
            start = time.monotonic()
            for endpoint in routes:
                check(version(endpoint) in (OLD, NEW), "unexpected version")
            samples.append((start, time.monotonic() - start))
            stopped.wait(0.5)

    with concurrent.futures.ThreadPoolExecutor(1) as pool:
        background = pool.submit(watch)
        try:
            yield
        finally:
            stopped.set()
            background.result()
    check(len(samples) > 10, "insufficient observation")
    gap = max(b[0] - a[0] for a, b in zip(samples, samples[1:]))
    print(f"PASS {len(samples)*len(routes)} status probes across both paths, zero errors, "
          f"max sampling gap {gap:.3f}s, max pair duration {max(s[1] for s in samples):.3f}s")


def rehearse(tmp, server):
    password = secrets.token_hex(24)
    pg = launch("pg", IMAGES["pg"], [
        "--tmpfs", "/var/lib/postgresql/data", "-e", "POSTGRES_DB=fixture",
        "-e", "POSTGRES_USER=fixture", "-e", f"POSTGRES_PASSWORD={password}"],
        ["postgres", "-c", "max_connections=24"])
    launch("cache", IMAGES["cache"], ["--tmpfs", "/data"],
           ["redis-server", "--save", "", "--appendonly", "no", "--requirepass", password])

    def ready():
        return not subprocess.run(["docker", "exec", pg, "pg_isready", "-h", "pg", "-U", "fixture"],
                                  capture_output=True, timeout=6).returncode

    eventually(ready, "postgres startup", 50)

    def sql(query, db="fixture"):
        return docker("exec", "-i", pg, "psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1",
                      "-U", "fixture", "-d", db, data=query.encode())

    check(sql("SHOW server_version_num") == "150020", "requires PostgreSQL 15.20")
    common = ["--memory", "288m", "--tmpfs", "/data", "-e", "BATCH_UPDATE_ENABLED=true",
              "-e", "BATCH_UPDATE_INTERVAL=5", "-e", "SQL_MAX_IDLE_CONNS=3",
              "-e", "SESSION_SECRET=" + secrets.token_hex(32), "-e", "CRYPTO_SECRET=" + secrets.token_hex(32),
              "-e", f"SQL_DSN=postgres://fixture:{password}@pg:5432/fixture?sslmode=disable",
              "-e", f"REDIS_CONN_STRING=redis://:{password}@cache:6379/0"]

    def app(name, image, worker=False):
        return launch(name, image, [*common, "-e", "NODE_NAME=" + name, "-e",
                                    "NODE_TYPE=" + ("slave" if worker else "master"),
                                    "-e", "SQL_MAX_OPEN_CONNS=" + ("4" if worker else "12")])

    old = app("baseline", IMAGES["old"])
    baseline = (addr(old), 3000)
    eventually(lambda: version(baseline) == OLD, "old master")
    proxy_file = tmp / "default.conf"
    proxy_file.write_text(config(baseline[0]))
    edge = launch("proxy", IMAGES["nginx"], [
        "--mount", f"type=bind,src={proxy_file},dst=/etc/nginx/conf.d/default.conf,readonly"])
    public, admin = [(addr(edge), port) for port in (8080, 8081)]
    eventually(lambda: version(public) == version(admin) == OLD, "both old routes")
    user = dict(username="fixture", password="Ts-" + secrets.token_hex(10) + "U8!")
    api(admin, "/api/setup", data=dict(user, confirmPassword=user["password"],
                                       SelfUseModeEnabled=False, DemoSiteEnabled=False))
    session = api(admin, "/api/user/login", data=user)["access_token"]
    dashboard(admin, session, OLD)
    channel = dict(name="synthetic", type=1, models=MODEL, group="default", auto_ban=0,
                   key=secrets.token_hex(16), base_url=f"http://{server.server_address[0]}:{server.server_port}")
    api(admin, "/api/channel/", session, dict(mode="single", channel=channel))
    api(admin, "/api/token/", session, dict(name="fixture", group="", expired_time=-1,
                                           remain_quota=5000000, unlimited_quota=False))
    item = api(admin, "/api/token/?p=0&page_size=20", session)["items"][0]
    key = api(admin, f"/api/token/{item['id']}/key", session, {})["key"]
    # With Redis the channel list is cached. AddChannel commits and queues a
    # sync_channels revision; it does not synchronously refresh this list.
    fixture_revision = sql("SELECT max(id) FROM system_tasks WHERE type='sync_channels'")
    check(fixture_revision.isdigit(), "channel revision not queued")
    eventually(lambda: sql("SELECT info::jsonb #>> '{sync,channels,revision}' FROM system_instances "
                           "WHERE node_name='baseline'") == fixture_revision, "channel sync")
    print("PASS channel cache reached the fixture revision before sending traffic")

    def balances(db="fixture"):
        return tuple(map(int, sql("SELECT u.quota,u.used_quota,t.remain_quota,t.used_quota "
                                  "FROM users u JOIN tokens t ON t.user_id=u.id WHERE t.name='fixture';",
                                  db).split("|")))

    start = balances()
    stream(public, key, "baseline", OLD)
    eventually(lambda: balances()[3] > start[3], "initial batch flush")
    cost = balances()[3] - start[3]

    def settled(n):
        delta = n * cost
        return balances() == (start[0]-delta, start[1]+delta, start[2]-delta, start[3]+delta)

    eventually(lambda: settled(1), "initial wallet and key reconciliation")
    backup = docker("exec", pg, "pg_dump", "-Fc", "-U", "fixture", "fixture", binary=True)
    sql("CREATE DATABASE recovery;")
    docker("exec", "-i", pg, "pg_restore", "--exit-on-error", "-U", "fixture", "-d", "recovery", data=backup)
    check(balances("recovery") == balances(), "backup round-trip")
    print("PASS rc.53 setup, existing login and key, synthetic Responses, PostgreSQL 15.20 recovery")

    sql(Path(__file__).with_name("expand.sql").read_text())
    check(sql("SELECT count(*) FROM tokens WHERE rolling_limits IS NOT NULL") == "0", "old keys")
    check(sql("SELECT count(*) FROM token_quota_events") == "0", "ledger")

    def schema():
        raw = docker("exec", pg, "pg_dump", "-s", "--no-owner", "--no-privileges", "-U", "fixture", "fixture")
        return [line for line in raw.splitlines() if not line.startswith(("\\", "--"))]

    expanded = schema()
    stream(public, key, "after-expand", OLD)
    worker = app("bridge", CANDIDATE, True)
    worker_addr = (addr(worker), 3000)
    eventually(lambda: version(worker_addr) == NEW, "temporary worker")
    dashboard(worker_addr, session, NEW)
    print("PASS additive expansion with old application still serving and new worker ready")

    def transfer(source, target, before, after, step):
        target_ip = addr(target)
        STARTED.clear()
        RELEASE.clear()
        with concurrent.futures.ThreadPoolExecutor(1) as pool:
            future = pool.submit(stream, public, key, f"hold-{step}", before)
            try:
                check(STARTED.wait(10), "no first event before reload")
                proxy_file.write_text(config(target_ip))
                docker("exec", edge, "nginx", "-t")
                docker("exec", edge, "nginx", "-s", "reload")
                eventually(lambda: all(request(route, "/fixture-hop")[2] == target_ip.encode()
                                       for route in (public, admin)), "both new proxy workers", 8)
                eventually(lambda: version(public) == version(admin) == after, "proxy reload", 8)
                dashboard(admin, session, after)
                stream(public, key, f"next-{step}", after)
                check(not future.done(), "old stream was not retained")
            finally:
                RELEASE.set()
            future.result()

        def quiet():
            return docker("exec", source, "awk", '$2 ~ /:0BB8$/ && $4=="01" {n++} END {print n+0}',
                          "/proc/net/tcp", "/proc/net/tcp6") == "0"

        eventually(quiet, "source socket drain")
        time.sleep(10.5)  # two rc.53 batch intervals, not an HTTP drain timeout
        check(quiet() and settled(2 + step * 2), f"drain and billing step {step}")
        print(f"PASS transition {step}: {before} -> {after}; login, JS, held SSE, new request and accounting")

    with observe([public, admin]):
        transfer(old, worker, OLD, NEW, 1)
        docker("stop", "--time", "30", old)
        primary = app("candidate", CANDIDATE)
        primary_addr = (addr(primary), 3000)
        eventually(lambda: version(primary_addr) == NEW, "new master")
        check(schema() == expanded, "unexpected schema changes on new master startup")
        transfer(worker, primary, NEW, NEW, 2)
        stream(public, key, "refund", NEW)
        time.sleep(10.5)
        check(settled(6), "failed request refund")
        check(sql("SELECT count(*) FROM token_quota_events") == "0", "unconfigured ledger remained empty")
        print("PASS new master migration stable; failed synthetic request fully refunded")
        transfer(primary, worker, NEW, NEW, 3)
        docker("stop", "--time", "30", primary)
        docker("start", old)
        restore = (addr(old), 3000)
        eventually(lambda: version(restore) == OLD, "rollback master")
        check(schema() == expanded, "unexpected schema changes on rollback")
        transfer(worker, old, NEW, OLD, 4)
        docker("stop", "--time", "30", worker)
        dashboard(admin, session, OLD)
    check(len(CALLS) == len(set(CALLS)) == 11 and settled(10), "request replay or ledger drift")
    print(f"PASS rollback without restoring stale data; 10 charges of {cost}, 1 refund, 0 duplicates")


def main():
    check(os.environ.get("GITHUB_ACTIONS") == "true" and os.environ.get("FIXTURE_RUNNER") == "github-hosted",
          "run only on a GitHub-hosted runner")
    for name, image in IMAGES.items():
        print("Pulling pinned", name)
        docker("pull", image, timeout=180)
    docker("network", "create", "--internal", NETWORK)
    try:
        net = json.loads(docker("network", "inspect", NETWORK))[0]
        gateway = net["IPAM"]["Config"][0]["Gateway"]
        check(net["Internal"] and ipaddress.ip_address(gateway).is_private, "internal network")
        with http.server.ThreadingHTTPServer((gateway, 0), Upstream) as server, tempfile.TemporaryDirectory() as tmp:
            threading.Thread(target=server.serve_forever, daemon=True).start()
            try:
                rehearse(Path(tmp), server)
            finally:
                server.shutdown()
    finally:
        for cid in reversed(CONTAINERS):
            docker("rm", "-fv", cid)
        docker("network", "rm", NETWORK)


if __name__ == "__main__":
    main()
