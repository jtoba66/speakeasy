#!/usr/bin/env python3
"""Make the paper's figures from the browser test's screenshots.

Run the browser test with a 0.25% vault so the fees match the onyx vault:
  PROTOCOL_BPS=25 SHOTS=/tmp/shots scripts/e2e-web.sh
then: python3 docs/paper/figures.py /tmp/shots
"""
import sys
from pathlib import Path

from PIL import Image

HERE = Path(__file__).resolve().parent
# figure name: (screenshot, crop box in its 1280x900 pixels, or None for whole)
FIGURES = {
    "f01-balance": ("05-balance", (395, 105, 895, 660)),
    "f02-send": ("06-typo", (395, 105, 895, 660)),
    "f03-withdraw": ("08-withdraw-review", (400, 150, 880, 700)),
    "f04-done": ("08-withdraw-done", (400, 240, 880, 600)),
    "f05-audit": ("11-audit", (260, 40, 1020, 760)),
    "f06-desktop": ("02-start", None),
    "f07-phone": ("13-phone", None),
}


def main(shots: str) -> None:
    out = HERE / "figures"
    for old in out.glob("*.png"):
        old.unlink()
    for name, (shot, box) in FIGURES.items():
        im = Image.open(Path(shots) / f"{shot}.png").convert("RGB")
        (im.crop(box) if box else im).save(out / f"{name}.png", optimize=True)
        print(out / f"{name}.png")


if __name__ == "__main__":
    main(sys.argv[1])
