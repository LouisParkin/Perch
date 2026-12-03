# Recorded `coli` output

These fixtures are the JSON and text the `coli` CLI prints for the commands
Perch's Colibri adapter runs. They are **derived from source** at the pinned
colibri commit `e479104ae01bdc40ce81e675299b1d230891b321` (upstream v2.2.0),
not captured from a live colibri: a live server holds about 20 GB of RAM.
Paths, pids and timestamps are illustrative.

| File | Command | Source |
|---|---|---|
| `start-moved-port.json` | `coli start --json --no-browser --no-ui` when port 8000 was taken | `c/setup_flow.py`: `cmd_start`, `start_server`, `server_status`, `urls` |
| `status-ready.json` | `coli status --json` while the server runs with an API key | `c/setup_flow.py`: `cmd_status`, `status_report`, `server_status` |
| `status-stopped.json` | `coli status --json` with nothing running | as above |
| `status-not-set-up.json` | `coli status --json` before `coli setup` | as above |
| `start-not-set-up.stderr` | `coli start --json` before `coli setup` (exit 1) | `c/setup_flow.py`: `cmd_start`, `run` |
| `stop.txt` | `coli stop --port 8001` (exit 0), without the banner | `c/coli`: `cmd_stop` |

Facts the fixtures encode:

- `coli start --json` starts in the background, waits up to 5 s, and prints the
  status: `state` is usually still `loading`. When the configured port is
  taken it moves to the next free one, saves that, and reports it in `urls`.
- With an API key set, `coli status` cannot read `/v1/models` or the authed
  `/health` fields, so `model_id` stays `null` and there is no `arch`.
- `coli start` has no `--api-key` flag; the `coli web` it runs takes
  `COLI_API_KEY` from the environment.
