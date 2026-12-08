# Demo

`run-demo.sh` drives a real Perch Run for an audience. Before each part it shows
a title card, and at each of Perch's decision points it "types" a prepared
answer. Perch does all the work for real: Cloud and Local model calls, tests,
Checkpoints and the draft PR.

## Before the demo

1. `perch init` once on the machine: Claude Code, Skills, credentials, colibri
   and the Local model, and the Tier.
2. A checkout of the demo Project on a branch that is pushed to `origin`, with
   Perch's Project setup committed. A Run refuses a base commit that `origin`
   lacks.
3. No earlier `perch/<slug>` branch or open PR for the same feature on the demo
   repository. A repeated description resumes, or asks about, the earlier Run.

## Live

```sh
PERCH=/path/to/perch demo/run-demo.sh /path/to/perch-demo-api   # any key advances
```

## Recording

```sh
asciinema rec --window-size 120x36 --idle-time-limit 3 \
  -c "env DEMO_AUTO=1 PERCH=/path/to/perch demo/run-demo.sh /path/to/perch-demo-api" perch-demo.cast
asciinema play -i 2 perch-demo.cast               # space pauses, ] jumps to the next part
agg --idle-time-limit 2 --speed 1.5 perch-demo.cast perch-demo.gif
ffmpeg -i perch-demo.gif -movflags faststart -pix_fmt yuv420p \
  -vf "scale=trunc(iw/2)*2:trunc(ih/2)*2" perch-demo.mp4
```

## Scenarios

A scenario is a small bash file that sets the feature, the prepared answers and the
intro card. `DEMO_SCENARIO=<file>` selects one:

- `rate-limiting.sh` (default): add per-client rate limiting to
  `LouisParkin/perch-demo-api`.
- `hello.sh`: build a hello-world HTTP service from scratch in
  `LouisParkin/perch-hello`. That repo starts with a `go.mod`, an empty `main.go`
  and a one-line README, plus the Project setup commit from `perch init`. The empty
  `main.go` is there because Perch's preflight needs a committed test command that
  passes, and `go test ./...` fails when there are no packages.

`DEMO_SCENARIO` takes a path, or a bare name such as `hello.sh` for a scenario in
`demo/`.

Other environment: `PERCH` (the binary, default `perch`), `DEMO_AUTO=1` (advance without
a key press), `DEMO_PAUSE` (seconds per card in auto mode, default 4) and
`DEMO_TYPE_DELAY` (seconds per typed character, default 0.012).
