#!/usr/bin/env python3
"""Composes store screenshots: a caption over a real capture of the app, at the size each
store wants. Captures come from the simulators and the emulator (see docs/BUILD.md).

  scripts/store-screenshots.py <captures dir> <out dir>

<captures dir> holds iphone/, ipad/ and android/, each with 1-library.png ... 5-playlists.png.
"""
import os, sys
from PIL import Image, ImageDraw, ImageFont, ImageFilter

CAPTIONS = [
    ("1-library", "Your library,\nyour server", "Plays the music collection you host yourself"),
    ("2-album", "Every album,\nas you filed it", "The original files, or a lighter stream on a slow connection"),
    ("3-now", "Keeps playing", "In the background, with lock-screen and headphone controls"),
    ("4-queue", "Line up\nwhat's next", "Reorder the queue, add to it, save it as a playlist"),
    ("5-playlists", "Playlists that\nfollow you", "Kept on your server, the same on every device"),
]
# name: (source folder, canvas size, share of the width the capture takes, corner radius of the capture)
TARGETS = {
    "ios-iphone": ("iphone", (1320, 2868), 0.80, 90),
    "ios-ipad": ("ipad", (2064, 2752), 0.74, 44),
    "android-phone": ("android", (1080, 1920), 0.70, 56),
}

def font(size, bold):
    for path, index in (("/System/Library/Fonts/HelveticaNeue.ttc", 1 if bold else 0), ("/System/Library/Fonts/Helvetica.ttc", 1 if bold else 0)):
        try: return ImageFont.truetype(path, size, index=index)
        except Exception: pass
    return ImageFont.load_default()

def background(size, tint):
    """The app's dark ground, with a soft glow in the capture's own colour behind it."""
    w, h = size
    bg = Image.new("RGB", size, (27, 28, 32))
    glow = Image.new("RGB", size, (27, 28, 32))
    d = ImageDraw.Draw(glow)
    d.ellipse([w * 0.05, h * 0.38, w * 0.95, h * 1.05], fill=tuple(int(27 + (c - 27) * 0.55) for c in tint))
    glow = glow.filter(ImageFilter.GaussianBlur(w // 5))
    return Image.blend(bg, glow, 0.9)

def compose(capture, size, share, radius, title, sub):
    w, h = size
    shot = Image.open(capture).convert("RGB")
    # the glow takes its colour from the middle of the capture (usually cover art)
    mid = shot.resize((8, 8)).getpixel((4, 3))
    im = background(size, mid)
    d = ImageDraw.Draw(im)
    unit = w / 1320
    ft, fs = font(int(118 * unit), True), font(int(46 * unit), False)
    y = int(150 * unit)
    for line in title.split("\n"):
        d.text((w // 2, y), line, font=ft, fill=(240, 241, 244), anchor="ma")
        y += int(134 * unit)
    y += int(22 * unit)
    d.text((w // 2, y), sub, font=fs, fill=(160, 164, 172), anchor="ma")
    y += int(130 * unit)
    sw = int(w * share)
    sh = int(shot.height * sw / shot.width)
    shot = shot.resize((sw, sh), Image.LANCZOS)
    mask = Image.new("L", (sw, sh), 0)
    ImageDraw.Draw(mask).rounded_rectangle([0, 0, sw - 1, sh - 1], radius=radius, fill=255)
    x = (w - sw) // 2
    shadow = Image.new("RGBA", size, (0, 0, 0, 0))
    ImageDraw.Draw(shadow).rounded_rectangle([x - 6, y + 24, x + sw + 6, y + sh + 40], radius=radius, fill=(0, 0, 0, 170))
    im = Image.alpha_composite(im.convert("RGBA"), shadow.filter(ImageFilter.GaussianBlur(int(40 * unit)))).convert("RGB")
    im.paste(shot, (x, y), mask)
    ImageDraw.Draw(im).rounded_rectangle([x, y, x + sw - 1, y + sh - 1], radius=radius, outline=(70, 72, 80), width=max(2, int(3 * unit)))
    return im

def main():
    src, out = sys.argv[1], sys.argv[2]
    for name, (folder, size, share, radius) in TARGETS.items():
        os.makedirs(os.path.join(out, name), exist_ok=True)
        for i, (shot, title, sub) in enumerate(CAPTIONS, 1):
            path = os.path.join(src, folder, shot + ".png")
            if not os.path.exists(path): print("missing", path); continue
            compose(path, size, share, radius, title, sub).save(os.path.join(out, name, f"{i}-{shot.split('-', 1)[1]}.png"), optimize=True)
        print(name, size)

if __name__ == "__main__":
    main()
