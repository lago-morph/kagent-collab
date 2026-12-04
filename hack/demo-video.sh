#!/usr/bin/env bash
# Records a phase's demo video against the live cluster (make demo-video PHASE=n).
#
#   1. test/demo/phase<n>/record.cjs runs in the pinned Playwright image
#      (hack/tool.sh): Chromium, 1280x720 at deviceScaleFactor 1, through the
#      demo port-forwards. It writes test/demo/out/raw.webm and the subtitles
#      (phase-<n>-demo.srt) timed from when each step happened.
#   2. A pinned ffmpeg image adds a black band below the page and burns the
#      subtitles into it, so they never cover the UI, and encodes H.264 mp4.
#   3. The mp4 and the .srt go to ai/demos/phase-<n>/.
#
# Needs the demo up (make demo-up PHASE=n) with every backend healthy.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
PHASE=${PHASE:-0}
# linuxserver/ffmpeg 9.0.2 (libass), by tag and multi-arch index digest.
FFMPEG_IMAGE=linuxserver/ffmpeg:9.0.2-cli-ls91@sha256:6570e68912d840b3923fc9e9e396af4b88199a19dad44b53ff117d80a90babf5

script=$ROOT/test/demo/phase$PHASE/record.cjs
out=$ROOT/test/demo/out
dest=$ROOT/ai/demos/phase-$PHASE
name=phase-$PHASE-demo
[[ -f $script ]] || { echo "demo-video: no $script" >&2; exit 2; }

curl -fsS http://localhost:8090/ui/api/health | grep -q '"ok":true' \
  || { echo "demo-video: /ui/api/health is not ok; run make demo-up PHASE=$PHASE" >&2; exit 1; }

rm -rf "$out"
mkdir -p "$out" "$dest"
"$ROOT/hack/tool.sh" playwright env NODE_PATH="$ROOT/ui/node_modules" node "$script" "$out"

# The band is 96 px; libass scales srt styles from a 288-line canvas, so
# FontSize 11 is about 31 px on the 816-px frame.
docker run --rm --entrypoint /usr/local/bin/ffmpeg --user "$(id -u):$(id -g)" -e XDG_CACHE_HOME=/tmp \
  -v "$out:/w" -w /w "$FFMPEG_IMAGE" -hide_banner -loglevel error -y \
  -i raw.webm \
  -vf "pad=1280:816:0:0:black,subtitles=$name.srt:fontsdir=/usr/share/fonts/truetype/dejavu:force_style='FontName=DejaVu Sans,FontSize=11,PrimaryColour=&H00FFFFFF,BorderStyle=1,Outline=0,Shadow=0,MarginV=5,Alignment=2'" \
  -c:v libx264 -preset slow -crf 27 -pix_fmt yuv420p -movflags +faststart -an "$name.mp4"

cp "$out/$name.mp4" "$out/$name.srt" "$dest/"
ls -l "$dest/$name.mp4" "$dest/$name.srt"
