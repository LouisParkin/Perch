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

Environment: `DEMO_FEATURE` (default "add per-client rate limiting"),
`DEMO_PAUSE` (seconds per card in auto mode), and `DEMO_TYPE_DELAY` (seconds per
typed character). The prepared answers suit the default feature on
`LouisParkin/perch-demo-api`.
