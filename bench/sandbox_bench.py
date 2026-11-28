#!/usr/bin/env python3
"""Agent-sandbox benchmark for Boat-compatible APIs (Ship and Boat).

Usage (keys from the environment, never from arguments):
    SHIP_URL=https://api.example SHIP_KEY=... BOAT_URL=https://boat.dev BOAT_KEY=... \
        python3 sandbox_bench.py --runs 3 --out results.json

Only sandboxes this script creates are touched (labelled bench=ship-vs-boat) and they are
deleted at the end, also on errors.

Metrics per provider (client side wall clock, seconds unless noted):
  api_rtt            GET /sandboxes round trip (network + API), p50 of 10
  create_ready       POST /sandboxes?wait=1 until state ready (cold start), per run
  create_parallel    3 creates at once, until all are ready (wall)
  first_exec         first command right after ready
  exec_rtt           `true` round trip, p50/p95 of 20
  cpu_single         single-thread Python loop (fixed work)
  cpu_multi          4 parallel processes of the same work (wall)
  disk_write_mbps    1 GiB dd with fdatasync
  small_files        create + stat + delete 10k files
  net_download_cdn   100 MB from a large PyPI wheel (Fastly CDN: nearest edge for everyone)
  net_download_eu    100 MB from proof.ovh.net (France: favours hosts in Europe)
  git_clone          git clone --depth 1 of expressjs/express
  npm_install        npm install in that clone (cold: no node_modules, empty npm cache)
  pip_install        uv pip / pip install requests numpy into a venv (empty cache)
  agent_task         clone + install + run the express test suite (a typical agent job,
                     fresh: empty npm cache)
  fork_ready         fork of a running sandbox until ready
  stop               stop (snapshot) until archived
  resume_ready       resume until ready (within the warm window)
"""
import argparse
import concurrent.futures as cf
import json
import os
import statistics
import sys
import time
import urllib.error
import urllib.request

LABELS = {"bench": "ship-vs-boat"}

WORKLOADS = {
    "cpu_single": "python3 -c 'import time\ndef w(_):\n  s=0\n  for i in range(30_000_000): s+=i*i\n  return s\nt=time.time()\nw(0)\nprint(time.time()-t)'",
    "cpu_multi": "python3 -c 'import time,multiprocessing as m\ndef w(_):\n  s=0\n  for i in range(30_000_000): s+=i*i\n  return s\nt=time.time()\nm.Pool(4).map(w,range(4))\nprint(time.time()-t)'",
    "disk_write": "cd /home/user && rm -f bench.bin && s=$(date +%s.%N) && dd if=/dev/zero of=bench.bin bs=1M count=1024 conv=fdatasync status=none && e=$(date +%s.%N) && rm -f bench.bin && python3 -c \"print(1024/($e-$s))\"",
    "small_files": "cd /home/user && rm -rf sf && mkdir sf && s=$(date +%s.%N) && python3 -c \"import os\nfor i in range(10000): open(f'sf/{i}','w').write('x')\nfor i in range(10000): os.stat(f'sf/{i}')\nfor i in range(10000): os.remove(f'sf/{i}')\" && e=$(date +%s.%N) && rmdir sf && python3 -c \"print($e-$s)\"",
    "net_download_cdn": "u=$(python3 -c \"import json,urllib.request;d=json.load(urllib.request.urlopen('https://pypi.org/pypi/torch/2.5.1/json'));print([f['url'] for f in d['urls'] if f['filename'].endswith('cp312-cp312-manylinux1_x86_64.whl')][0])\") && curl -fsS -r 0-104857599 -o /dev/null -w '%{speed_download} %{size_download}' \"$u\" | python3 -c 'import sys;sp,sz=sys.stdin.read().split();print(float(sp)*8/1e6 if float(sz)>5e7 else \"nan\")'",
    "net_download_eu": "curl -fsS -o /dev/null -w '%{speed_download} %{size_download}' 'https://proof.ovh.net/files/100Mb.dat' | python3 -c 'import sys;sp,sz=sys.stdin.read().split();print(float(sp)*8/1e6 if float(sz)>5e7 else \"nan\")'",
    "git_clone": "cd /home/user && rm -rf express && s=$(date +%s.%N) && git clone -q --depth 1 https://github.com/expressjs/express && e=$(date +%s.%N) && python3 -c \"print($e-$s)\"",
    "npm_install": "cd /home/user/express && rm -rf node_modules package-lock.json ~/.npm && s=$(date +%s.%N) && npm install --silent --no-audit --no-fund >/dev/null 2>&1 && e=$(date +%s.%N) && python3 -c \"print($e-$s)\"",
    "pip_install": "cd /home/user && rm -rf venv && (uv cache clean -q >/dev/null 2>&1; rm -rf ~/.cache/pip ~/.cache/uv) && s=$(date +%s.%N) && (if command -v uv >/dev/null; then uv venv -q venv && VIRTUAL_ENV=$PWD/venv uv pip install -q requests numpy; else python3 -m venv venv && venv/bin/pip install -q requests numpy; fi) && e=$(date +%s.%N) && python3 -c \"print($e-$s)\"",
    "agent_task": "cd /home/user && rm -rf agent ~/.npm && s=$(date +%s.%N) && git clone -q --depth 1 https://github.com/expressjs/express agent && cd agent && npm install --silent --no-audit --no-fund >/dev/null 2>&1 && npx mocha --require test/support/env --reporter dot --check-leaks test/ test/acceptance/ >/tmp/t.log 2>&1; rc=$?; e=$(date +%s.%N) && python3 -c \"print($e-$s)\" && echo rc=$rc",
}


class API:
    def __init__(self, name, url, key):
        self.name, self.base, self.key = name, url.rstrip("/") + "/api/v1", key

    def call(self, method, path, body=None, timeout=600):
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(self.base + path, data=data, method=method)
        req.add_header("Authorization", "Bearer " + self.key)
        req.add_header("Accept", "application/json")
        if method == "DELETE" and path.startswith("/sandboxes/"):
            sid = path.split("/")[2].split("?")[0]
            req.add_header("X-Ship-Confirm-Delete", sid)
            req.add_header("X-Boat-Confirm-Delete", sid)
        if data is not None:
            req.add_header("Content-Type", "application/json")
        try:
            with urllib.request.urlopen(req, timeout=timeout) as r:
                txt = r.read().decode()
        except urllib.error.HTTPError as e:
            txt = e.read().decode()
            raise RuntimeError(f"{self.name} {method} {path}: HTTP {e.code}: {txt[:300]}")
        return json.loads(txt) if txt else {}

    def remove(self, sid):
        """Delete, or stop when the key may not delete (scoped keys)."""
        try:
            self.call("DELETE", f"/sandboxes/{sid}")
        except RuntimeError as e:
            if "sandbox.delete" not in str(e) and "403" not in str(e):
                raise
            self.call("POST", f"/sandboxes/{sid}/stop", {})

    def get(self, sid):
        r = self.call("GET", f"/sandboxes/{sid}")
        return r.get("sandbox", r)

    def wait_state(self, sid, states, timeout=300):
        t0 = time.time()
        while time.time() - t0 < timeout:
            s = self.get(sid)
            if s.get("state") in states:
                return s
            if s.get("state") == "error":
                raise RuntimeError(f"{self.name} {sid} error: {s.get('error')}")
            time.sleep(0.25)
        raise RuntimeError(f"{self.name} {sid} not {states} after {timeout}s")

    def exec(self, sid, cmd, timeout=600):
        return self.call("POST", f"/sandboxes/{sid}/commands", {"command": cmd, "timeout": timeout}, timeout=timeout + 30)


def pct(xs, p):
    xs = sorted(xs)
    if not xs:
        return None
    k = (len(xs) - 1) * p / 100
    f = int(k)
    c = min(f + 1, len(xs) - 1)
    return xs[f] + (xs[c] - xs[f]) * (k - f)


def timed(fn):
    t = time.perf_counter()
    out = fn()
    return time.perf_counter() - t, out


def bench(api, runs, created, log, reps=3):
    res = {"provider": api.name}
    rtts = [timed(lambda: api.call("GET", "/sandboxes?limit=1"))[0] for _ in range(10)]
    res["api_rtt_p50"] = pct(rtts, 50)

    creates, first = [], []
    keep = None
    for i in range(runs):
        for attempt in range(30):  # a just-deleted sandbox may hold capacity for a moment
            try:
                t, r = timed(lambda: api.call("POST", "/sandboxes?wait=1", {"type": "default", "labels": LABELS, "name": f"bench-{i}", "ttlSeconds": 1800}))
            except RuntimeError as e:
                if "capacity" not in str(e) or attempt == 29:
                    raise
                time.sleep(3)
                continue
            sb = r.get("sandbox", r)
            if sb.get("state") == "error" and "capacity" in str(sb.get("error")):
                api.remove(sb["id"])
                time.sleep(3)
                continue
            break
        created.append(sb["id"])
        if sb.get("state") != "ready":
            t2, sb = timed(lambda: api.wait_state(sb["id"], {"ready", "idle", "running"}))
            t += t2
        creates.append(t)
        tf, _ = timed(lambda: api.exec(sb["id"], "echo hi"))
        first.append(tf)
        log(f"{api.name} create #{i+1}: {t:.2f}s, first exec {tf:.2f}s")
        if i < runs - 1:
            api.remove(sb["id"])
        else:
            keep = sb["id"]
    res["create_ready"] = creates
    res["first_exec"] = first

    # Three creates at once (agents fan out): wall time until all are ready.
    def one(i):
        r = api.call("POST", "/sandboxes?wait=1", {"type": "default", "labels": LABELS, "name": f"bench-par-{i}", "ttlSeconds": 1800})
        sb = r.get("sandbox", r)
        created.append(sb["id"])
        if sb.get("state") != "ready":
            sb = api.wait_state(sb["id"], {"ready", "idle", "running"})
        return sb["id"]
    try:
        t, ids = timed(lambda: list(cf.ThreadPoolExecutor(3).map(one, range(3))))
        res["create_parallel"] = t
        log(f"{api.name} 3 parallel creates: {t:.2f}s")
        for x in ids:
            api.remove(x)
    except Exception as e:
        log(f"{api.name} parallel create failed: {e}")
        res["create_parallel"] = None

    sid = keep
    ex = [timed(lambda: api.exec(sid, "true"))[0] for _ in range(20)]
    res["exec_rtt_p50"], res["exec_rtt_p95"] = pct(ex, 50), pct(ex, 95)
    log(f"{api.name} exec rtt p50 {res['exec_rtt_p50']*1000:.0f} ms")

    info = api.exec(sid, "nproc; free -m | awk '/Mem/{print $2}'; uname -r; cat /proc/cpuinfo | grep -m1 'model name'; lscpu | grep -m1 '^Model:'; python3 -V; node -v")
    res["machine"] = (info.get("stdout") or "").strip().splitlines()

    for name in ["cpu_single", "cpu_multi", "disk_write", "small_files", "net_download_cdn", "net_download_eu", "git_clone", "npm_install", "pip_install", "agent_task"]:
        vals, runs = [], []
        for _ in range(reps):
            t, r = timed(lambda: api.exec(sid, WORKLOADS[name], timeout=900))
            out = (r.get("stdout") or "").strip().splitlines()
            val = None
            try:
                val = float(out[0])
            except (ValueError, IndexError):
                pass
            if val is not None and val == val:
                vals.append(val)
            runs.append({"value": val, "wall": t, "exit": r.get("exitCode"), "extra": out[1:], "stderr": (r.get("stderr") or "")[-300:] if r.get("exitCode") else ""})
        res[name] = {"value": statistics.median(vals) if vals else None, "values": vals, "runs": runs}
        log(f"{api.name} {name}: median {res[name]['value']} of {vals}")

    # Fork of the running sandbox (it has a cloned repo and node_modules now).
    try:
        t, r = timed(lambda: api.call("POST", f"/sandboxes/{sid}/fork?wait=1", {"labels": LABELS, "name": "bench-fork", "ttlSeconds": 1800}))
    except RuntimeError as e:
        if "403" not in str(e):
            raise
        log(f"{api.name} fork not allowed for this key: skipped")
        t, r = None, {}
    forks = r.get("sandboxes") or ([r["sandbox"]] if r.get("sandbox") else [])
    for f in forks:
        created.append(f["id"])
    if t is not None and forks and forks[0].get("state") not in ("ready", "idle", "running"):
        t2, _ = timed(lambda: api.wait_state(forks[0]["id"], {"ready", "idle", "running"}))
        t += t2
    res["fork_ready"] = t
    if forks:
        chk = api.exec(forks[0]["id"], "test -d /home/user/express/node_modules && echo has-node-modules")
        res["fork_has_state"] = "has-node-modules" in (chk.get("stdout") or "")
        api.remove(forks[0]["id"])
    if t is not None:
        log(f"{api.name} fork ready {t:.2f}s")

    t, _ = timed(lambda: (api.call("POST", f"/sandboxes/{sid}/stop?wait=1", {}), api.wait_state(sid, {"archived"})))
    res["stop"] = t
    t, _ = timed(lambda: (api.call("POST", f"/sandboxes/{sid}/resume?wait=1", {}), api.wait_state(sid, {"ready", "idle", "running"})))
    res["resume_ready"] = t
    chk = api.exec(sid, "test -d /home/user/express && echo kept")
    res["resume_kept_disk"] = "kept" in (chk.get("stdout") or "")
    log(f"{api.name} stop {res['stop']:.2f}s, resume {res['resume_ready']:.2f}s")
    return res


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--runs", type=int, default=3)
    ap.add_argument("--out", default="results.json")
    ap.add_argument("--only", default="")
    ap.add_argument("--reps", type=int, default=3, help="repetitions of each workload")
    a = ap.parse_args()
    apis = []
    if os.environ.get("SHIP_KEY") and a.only in ("", "ship"):
        apis.append(API("ship", os.environ["SHIP_URL"], os.environ["SHIP_KEY"]))
    if os.environ.get("BOAT_KEY") and a.only in ("", "boat"):
        apis.append(API("boat", os.environ.get("BOAT_URL", "https://boat.dev"), os.environ["BOAT_KEY"]))

    def log(m):
        print(time.strftime("%H:%M:%S"), m, flush=True)

    results = {}
    for api in apis:
        created = []
        try:
            results[api.name] = bench(api, a.runs, created, log, a.reps)
        except Exception as e:  # keep the other provider's results
            log(f"{api.name} FAILED: {e}")
            results[api.name] = {"provider": api.name, "error": str(e)}
        finally:
            for sid in created:
                try:
                    api.remove(sid)
                except Exception:
                    pass
        with open(a.out, "w") as f:
            json.dump(results, f, indent=2)
    print(json.dumps(results, indent=2))


if __name__ == "__main__":
    main()
