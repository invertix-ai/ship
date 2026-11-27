"""Python SDK smoke test against a live shipd (SHIP_API_URL, SHIP_API_KEY).

Run with PYTHONPATH=sdk/python/src. Prints "PY-SDK-OK" on success; any failure raises.
"""
import os
import sys

from ship_sdk import Ship

ship = Ship(api_key=os.environ["SHIP_API_KEY"], base_url=os.environ["SHIP_API_URL"])

with ship.create(type="small", name="py-sdk", labels={"via": "python"}) as sb:
    assert sb.state == "ready", sb.state
    r = sb.exec("echo py-42")
    assert r.exit_code == 0 and r.stdout.strip() == "py-42", (r.exit_code, r.stdout)
    sb.files.write("/home/user/py.txt", "from python\n")
    assert sb.files.read("/home/user/py.txt") == "from python\n"
    r = sb.exec("false")
    assert r.exit_code == 1, r.exit_code
    events = []
    for ev in sb.stream("echo streamed"):
        events.append(ev.type)
    assert "exit" in events, events
    sb.stop()
    sb.resume()
    assert sb.exec("cat /home/user/py.txt").stdout == "from python\n"
    forks = sb.fork(name="py-fork")
    fork = forks[0] if isinstance(forks, list) else forks
    try:
        assert fork.exec("cat /home/user/py.txt").stdout == "from python\n"
    finally:
        fork.delete()
listed = [s.name for s in ship.sandboxes.list()]
print("listed", listed, file=sys.stderr)
print("PY-SDK-OK")
