# uptime-keeper

Small Go service for a VPS. It discovers listening ports and Docker containers, and messages you on Telegram when the ones **you chose** go down or come back. Quiet by default: one line per change, tap **Details** for more.

## Setup (about 5 minutes)

1. **Telegram bot**: talk to @BotFather, `/newbot`, copy the token.
2. **Self-down alert** (recommended): this is what tells you if the watcher or the VPS dies.
   - Sign up free at healthchecks.io and click **Add Check**: period 1 min, grace 1 min.
   - **Integrations** > add **Telegram** and link your chat (without this it won't message you).
   - Copy the check's ping URL, like `https://hc-ping.com/xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx`. This is your `healthchecks_url` / `HEALTHCHECKS_URL`. Use it plain, the watcher adds `/fail` itself on shutdown.
   - The watcher pings it every loop. If pings stop, Healthchecks messages you.
3. On the VPS (installs Go if missing, builds, installs the systemd service, starts it; asks for the token/URL on first run):
   ```
   git clone <your-repo> && cd uptime-keeper && sudo ./setup.sh
   ```
   Update later: `git pull && sudo ./setup.sh` (keeps your config, rebuilds, restarts).
   Restart only (e.g. after editing `/opt/uptime-keeper/config.json`): `sudo ./restart.sh`.
4. Or pre-create `config.json` (see `config.example.json`) before running `setup.sh` to skip the prompts.
5. Message your bot anything. It replies with your chat id. Put it in `/opt/uptime-keeper/config.json` as `chat_id`, then `systemctl restart uptime-keeper`. Only that chat is ever answered.

## Using it

Commands appear in Telegram's `/` menu (registered on every start).

| Command | What it does |
|---|---|
| `/ports` | Listening ports with name and working dir. Tap to watch/unwatch (✅ = watched, ➖ = not watched; tap to flip) |
| `/bots` | Detected Telegram bots (named by working dir). A process counts if it is connected to Telegram, has a `TELEGRAM*`/`BOT_TOKEN` env var, or has "telegram" in its dir/command |
| `/procs` | All running processes, for anything `/bots` misses |
| `/docker` | Containers. Tap to watch/unwatch (✅ = watched, ➖ = not watched; tap to flip) |
| `/watching` | Watchlist with state, tap for details |
| `/status` | One-line summary |
| `/disks` | Current disk space and inode usage for automatically monitored local filesystems |
| `/memory` | Available RAM, swap usage, memory pressure, kernel OOM kills, and active alert state |
| `/watch <port or container>` / `/unwatch ...` | Manage the watchlist |
| `/name <port or container> <label>` | Manual name (`-` clears) |

**New ports:** when a port starts listening for the first time you get `🆕 name :port is now listening` with a **Watch** button. The first run only records what is already running, so you are not flooded.

Names are auto-picked: your manual name, else the container name, else the process working-directory name, else the process name. Ports, containers, and processes only alert after you watch them; disks and memory are monitored automatically.

Alerts: `🔴 my-bot :8080 DOWN` / `🟢 my-bot :8080 UP (down 4m)`. A target must fail `fail_threshold` checks in a row (default 3 × 30s) before it is DOWN, so blips stay quiet. Details shows error, since when, last-seen process/dir/command, and recent history.

## Disk monitoring (automatic)

Every VPS automatically checks its writable local disk filesystems on startup and
every 60 seconds. Existing installations need no config changes or watch commands:
update with `git pull && sudo ./setup.sh`, then send `/disks` to see current usage.
The host service reads Linux mount information directly; no new packages, ports,
credentials, or agents are needed.

- One warning at **85%**, one critical alert at **95%**, and one recovery when usage
  falls **below 80%**. There are **no repeating alerts** while a problem persists.
- Space and inode usage are monitored independently. Inodes are file slots; running
  out can prevent new files even when disk space remains.
- Alerts include hostname, device, mount point, usage, and available space. A disk
  already above a threshold at installation alerts on the first check.
- Alert state survives restarts. After an alert, fluctuations above 80% do not
  rearm it; a warning can still escalate to critical. Only recovery rearms both levels.
- Root, data, and boot filesystems are included; RAM filesystems, network mounts,
  read-only mounts, Snap loop images, and Docker overlays are excluded. Bind mounts
  of the same filesystem are counted once. New local mounts are picked up automatically.
- Failed readings are logged with rate limiting and never count as recovery.

## RAM monitoring (automatic)

No additional setup or config is required. Send `/memory` for a live reading.
Memory is checked every **30 seconds**, using Linux's `MemAvailable` estimate,
which includes reclaimable memory rather than alerting on a high "used" percentage.
See the [kernel meminfo documentation](https://www.kernel.org/doc/html/latest/filesystems/proc.html#meminfo).

For a VPS with 16 GiB of RAM or more, the defaults are:

| State | Available RAM | Sustained duration |
|---|---|---|
| Warning | Below 1 GiB | 5 minutes |
| Critical | Below 500 MiB | 1 minute |
| Recovery | Above 1.5 GiB, with low pressure | 5 minutes |

Smaller VPSes scale these three limits proportionally to RAM (for example, an
8 GiB host uses 512 MiB / 250 MiB / 768 MiB). `/memory` shows the actual limits.
Durations require consecutive valid readings; short dips, failed readings, and
gaps in monitoring do not count as sustained trouble or recovery.

- On kernels with [Pressure Stall Information (PSI)](https://docs.kernel.org/accounting/psi.html),
  the monitor also alerts if memory stalls persist, even with available RAM:
  `some avg60` at least **20% for 5 minutes** gives a warning; `full avg60` at least
  **10% for 1 minute** gives a critical alert. These are the project's initial defaults.
  Recovery requires `some avg60` below 10% and `full avg60` below 5%, as well as
  sufficient RAM, for five minutes. The command shows both 60-second stall averages.
- New kernel OOM kills (`oom_kill` in `/proc/vmstat`) trigger a critical notification
  on the next check. The first reading establishes a baseline; old kills are not
  replayed on installation or reboot. A new OOM during an existing critical alert
  gets one OOM notification; further kills stay quiet until sustained recovery.
  This is a host kernel counter, not a per-process report, and does not cover
  userspace tools such as `systemd-oomd` killing processes preemptively.
- There are no repeating warning/critical messages or critical-to-warning downgrade
  messages. Recovery rearms alerts. Alert state and the OOM baseline survive service
  restarts; pending observation windows restart because downtime was not observed.
- Swap usage is displayed, but never triggers an alert by itself. RAM checks still
  work when PSI or OOM counters are unavailable; `/memory` reports missing features.
- Every ten seconds the monitor samples Linux memory and I/O pressure, swap and
  reclaim counters, and process activity. It keeps the preceding two minutes in
  memory. A critical alert saves the latest capture beside `state_file` with
  `.memory-incident.json` appended (by default `state.json.memory-incident.json`).
  Each capture replaces the previous one. Process entries include names and PIDs,
  RSS changes, major page faults and block I/O delay, with no command arguments.
  With the default systemd install, read it with
  `sudo cat /opt/uptime-keeper/state.json.memory-incident.json`.
- Normal checks produce no log entries. Errors use the existing ten-minute log
  rate limit.

A sudden freeze can still prevent local alerts from being delivered. Keep the
external Healthchecks heartbeat enabled to detect when the watcher stops responding.

## When the watcher itself is down

- Healthchecks.io notices missing pings and alerts you (needs step 2).
- On any stop it can handle (`systemctl stop`, normal reboot, SIGTERM) it sends `🟠 watcher stopping` and pings Healthchecks `/fail`, so you are told right away. A crash, kill -9, OOM or dead VPS cannot send anything; for those Healthchecks.io alerts when pings stop (set period 1 min, grace 1 min to be told within ~2 min). That also covers a server that reboots and the watcher fails to start: no pings, so you get alerted.
- systemd restarts it within 5s on crash, and on start it sends `🟢 watcher started` plus anything still down, so a silent restart is visible.
- State is in `state.json`, so restarts do not re-alert.

## Logging

Nothing is logged for normal checks. A repeating error is logged at most once per 10 minutes (with a suppressed count), Telegram polling backs off up to 1 minute, and the systemd unit rate-limits the journal. A persistent failure cannot fill the disk. Check with `journalctl -u uptime-keeper --disk-usage`.

## Notes

- Linux only for port discovery (reads `/proc`); run as root so owning processes are visible.
- Docker is read through `/var/run/docker.sock` (`docker_socket` to change).
- Config can also come from `TELEGRAM_TOKEN`, `TELEGRAM_CHAT_ID`, `HEALTHCHECKS_URL` (see `.env.example`). They override `config.json`. The binary does not read `.env` itself; load it with systemd `EnvironmentFile=/opt/uptime-keeper/.env` or `set -a; . .env; set +a`.
