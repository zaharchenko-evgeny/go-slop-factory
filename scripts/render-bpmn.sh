#!/bin/sh
# Draws every BPMN example under docs/ as an SVG beside it, for the pictures in the documentation.
# Needs Node.js. PUPPETEER_EXECUTABLE_PATH names a Chrome of your own; without it, one is downloaded.
set -eu
cd "$(dirname "$0")/.."
set --
for f in docs/*/*.bpmn; do set -- "$@" "$f:${f%.bpmn}.svg"; done
npx --yes bpmn-to-image@0.10.0 --no-title --no-footer "$@"

# A white background and a margin, so that the lines show on a dark page and are not cut at the edge.
for f in docs/*/*.bpmn; do
  node -e '
    const fs = require("fs"), f = process.argv[1], m = 12;
    const s = fs.readFileSync(f, "utf8").replace(/width="[\d.]+" height="[\d.]+" viewBox="([-\d.]+) ([-\d.]+) ([\d.]+) ([\d.]+)"([^>]*)>/, (_, x, y, w, h, rest) => {
      const box = [Math.floor(x - m), Math.floor(y - m), Math.ceil(+w + 2 * m), Math.ceil(+h + 2 * m)];
      return `width="${box[2]}" height="${box[3]}" viewBox="${box.join(" ")}"${rest}><rect x="${box[0]}" y="${box[1]}" width="${box[2]}" height="${box[3]}" fill="white"/>`;
    });
    fs.writeFileSync(f, s.trimEnd() + "\n");' "${f%.bpmn}.svg"
done
