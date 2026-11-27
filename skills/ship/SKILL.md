---
name: ship
description: Use Ship sandboxes (full Ubuntu VMs with root, Docker, SSH, desktop) to run untrusted or heavy code, run test suites in parallel forks, preview web apps on public URLs, or hand tasks to coding agents inside a sandbox. Triggers on "sandbox", "run this in a VM", "run tests in parallel", "spin up a machine", "preview URL", "ship new", "ship exec", or any work that should not touch the local machine.
---

# Ship sandboxes

Ship gives you disposable Ubuntu 24.04 machines. Each sandbox has root, systemd, Docker, SSH,
a desktop, and its own network policy. You can stop, resume and fork them. Drive them with the
`ship` CLI (or the `ship mcp` tools, which mirror the same operations).

## When to use a sandbox

- The code is untrusted, or the command could damage the local machine (installs, `rm -rf`, migrations).
- The job needs Linux, Docker, root, lots of CPU, or a clean environment (reproduce CI).
- You want parallelism: one prepared sandbox, N forks, one test shard each.
- You need a URL someone else can open (web preview, webhook receiver, demo).
- You want a coding agent to work on its own machine while you do something else.

Do not use one for quick local reads or edits you can do safely in the workspace.

## Ground rules

- Output is JSON when stdout is not a terminal; parse it with `jq`. Streaming commands
  (`new`, `fork`, `prompt`, `events`) print JSON Lines.
- `ship exec` exits with the remote exit code (124 = timeout). Trust the exit code.
- Commands run as `user` in `/home/user` with `bash -lc`. Add `--root` for root.
- Default exec timeout is 30 s. Use `--timeout 600`, or `--timeout 0` for no limit (streams live).
- Sandboxes auto-stop 1 hour after start. Extend with `ship extend <id> --hours 4`.
- `current` = the last sandbox you created or forked. Most commands default to it.
- Always clean up: `ship delete <id> --yes` when done (or use `ship run`, which deletes for you).
- Errors in JSON mode end with `{"event":"error","error":...,"code":...,"status":...}`.

## Setup

```bash
ship status --check || ship login --key-stdin <<< "$SHIP_API_KEY"
# No key? `ship login --no-wait --json` prints a claimUrl: show it to the human, then `ship login --wait`.
```

## Core loop

```bash
id=$(ship new --json | jq -r 'select(.event=="ready") | .id')
ship push $id . --exclude node_modules --exclude .git     # -> /home/user/<folder>
ship exec $id --cwd <folder> --timeout 600 -- npm ci
ship exec $id --cwd <folder> --timeout 600 -- npm test; echo "exit $?"
ship scp $id:/home/user/<folder>/coverage.xml ./coverage.xml
ship delete $id --yes
```

One-shot (create, push, run, print cost, delete; exit code of the command):

```bash
ship run --push . --timeout 1800 -- make test
```

## Long-running commands

```bash
pid=$(ship exec $id --detach --json "./server.sh" | jq .processId)
ship exec $id --status $pid        # status + output tail
ship exec $id --attach $pid        # follow until it exits; exits with its code
ship exec $id --kill $pid
ship history $id                   # past commands; `ship history $id <cmd-id>` for output
```

## Parallel tests with forks

Prepare once, then fork: forks copy the disk (deps installed, repo checked out).

```bash
base=$(ship new --json | jq -r 'select(.event=="ready") | .id')
ship push $base . && ship exec $base --cwd app --timeout 900 -- npm ci
ids=$(ship fork $base --count 4 --json | jq -r 'select(.event=="ready") | .id')
i=0; for f in $ids; do
  i=$((i+1))
  ship exec $f --cwd app --timeout 0 -- npx jest --shard=$i/4 > shard-$i.log 2>&1 &
done; wait
for f in $ids $base; do ship delete $f --yes; done
```

Save a prepared machine for later runs: `ship snapshot $base ci-base`, then `ship new --from ci-base`.

## Previews and access

```bash
ship exec $id --detach -- npm run dev -- --host 0.0.0.0 --port 3000
ship host $id 3000 --json | jq -r .url           # tokenized URL; --public for none
ship host $id 5173 --localhost                    # server bound to 127.0.0.1 only
ship desktop $id                                   # browser desktop URL (computer use)
ship ssh $id                                       # interactive; `ship ssh $id -- cmd` for one command
ship forward $id --remote 5432 --local 15432       # local port -> sandbox port
```

## Network policy

```bash
ship new --network allow --allow github.com --allow '*.npmjs.org'
ship network set $id deny                          # cut egress (enforced outside the VM)
ship network set $id --allow-from me               # only your IP keeps SSH/raw ports
```

## Integrated coding agents

Sandboxes can run Claude Code, Codex and other harnesses with credentials from a profile.

```bash
ship prompt $id --provider claude "Fix the failing tests and commit"   # prints work live, waits
ship prompt $id --no-follow --new "Investigate the flaky test"         # start a second conversation
ship events $id --follow --json                                         # watch everything
ship steer $id "Only touch the auth module"                            # add to the running turn
ship interrupt $id
ship conversations $id
```

`prompt` exits 0 when the turn finished and 1 when it failed. With `--json` the last line is
`{"event":"result","status":...,"result":...}`.

## Cleanup checklist

- `ship list --json | jq -r '.sandboxes[] | select(.labels.task=="mine") | .id'` (label your sandboxes with `--label task=mine`).
- Delete what you created. Stop (`ship stop`) what you want to keep for later: disks survive, cost stops.
- Check spend with `ship usage` and capacity with `ship limits`.
