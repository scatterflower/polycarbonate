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
    feature_graphic(src, out)
    apple_creative(src, out)



def feature_graphic(src, out):
    """Google Play's 1024x500 banner: the icon and name beside two captures."""
    W, H = 1024, 500
    here = os.path.dirname(os.path.abspath(__file__))
    shots = [Image.open(os.path.join(src, "android", n + ".png")).convert("RGB") for n in ("3-now", "1-library")]
    im = background((W, H), shots[0].resize((8, 8)).getpixel((4, 3))).convert("RGBA")
    for i, shot in enumerate(reversed(shots)):
        sw = 230
        shot = shot.resize((sw, int(shot.height * sw / shot.width)), Image.LANCZOS)
        mask = Image.new("L", shot.size, 0)
        ImageDraw.Draw(mask).rounded_rectangle([0, 0, shot.width - 1, shot.height - 1], radius=22, fill=255)
        x, y = (760, 110) if i == 0 else (560, 50)
        shadow = Image.new("RGBA", (W, H), (0, 0, 0, 0))
        ImageDraw.Draw(shadow).rounded_rectangle([x - 4, y + 10, x + sw + 4, y + shot.height], radius=22, fill=(0, 0, 0, 180))
        im = Image.alpha_composite(im, shadow.filter(ImageFilter.GaussianBlur(18)))
        im.paste(shot, (x, y), mask)
        ImageDraw.Draw(im).rounded_rectangle([x, y, x + sw - 1, y + shot.height - 1], radius=22, outline=(70, 72, 80), width=2)
    icon = Image.open(os.path.join(here, "..", "web", "static", "icon-512.png")).convert("RGBA").resize((112, 112), Image.LANCZOS)
    mask = Image.new("L", icon.size, 0)
    ImageDraw.Draw(mask).rounded_rectangle([0, 0, 111, 111], radius=25, fill=255)
    im.paste(icon, (64, 118), mask)
    d = ImageDraw.Draw(im)
    d.text((64, 258), "Polycarbonate", font=font(60, True), fill=(240, 241, 244))
    d.text((66, 336), "Your music library,", font=font(27, False), fill=(170, 174, 182))
    d.text((66, 372), "played from your own server", font=font(27, False), fill=(170, 174, 182))
    os.makedirs(os.path.join(out, "android-feature"), exist_ok=True)
    im.convert("RGB").save(os.path.join(out, "android-feature", "feature-1024x500.png"), optimize=True)
    print("android-feature (1024, 500)")


def _phone(im, shot, x, y, w, radius):
    """Pastes a capture with rounded corners, a shadow and a hairline edge."""
    shot = shot.resize((w, int(shot.height * w / shot.width)), Image.LANCZOS)
    mask = Image.new("L", shot.size, 0)
    ImageDraw.Draw(mask).rounded_rectangle([0, 0, shot.width - 1, shot.height - 1], radius=radius, fill=255)
    shadow = Image.new("RGBA", im.size, (0, 0, 0, 0))
    ImageDraw.Draw(shadow).rounded_rectangle([x - 10, y + 30, x + w + 10, y + shot.height + 10], radius=radius, fill=(0, 0, 0, 190))
    im = Image.alpha_composite(im, shadow.filter(ImageFilter.GaussianBlur(w // 12)))
    im.paste(shot, (x, y), mask)
    ImageDraw.Draw(im).rounded_rectangle([x, y, x + w - 1, y + shot.height - 1], radius=radius, outline=(70, 72, 80), width=max(2, w // 160))
    return im

def _fit(text, bold, width, size):
    """The largest font up to `size` at which the text is no wider than `width`."""
    probe = ImageDraw.Draw(Image.new("RGB", (8, 8)))
    while size > 20 and probe.textlength(text, font=font(size, bold)) > width: size -= 4
    return font(size, bold)

def _icon(size):
    here = os.path.dirname(os.path.abspath(__file__))
    icon = Image.open(os.path.join(here, "..", "web", "static", "icon-512.png")).convert("RGBA").resize((size, size), Image.LANCZOS)
    mask = Image.new("L", icon.size, 0)
    ImageDraw.Draw(mask).rounded_rectangle([0, 0, size - 1, size - 1], radius=int(size * 0.225), fill=255)
    return icon, mask

def apple_creative(src, out):
    """The App Store's product page header (21:9) and search results image (3:2).
    The store crops both differently on each device; only a box in the middle (the
    'art safe area' in Apple's creative assets specification) is always in view, so
    the name and line sit inside it and the captures around it may be cut off."""
    shots = {n: Image.open(os.path.join(src, "iphone", n + ".png")).convert("RGB") for n in ("1-library", "2-album", "3-now", "4-queue", "5-playlists")}
    tint = shots["3-now"].resize((8, 8)).getpixel((4, 3))
    WHITE, GREY = (240, 241, 244), (170, 174, 182)

    # Header: 3840x1646, safe area 1646x661 at (1097, 493).
    W, H = 3840, 1646
    im = background((W, H), tint).convert("RGBA")
    for n, x, y in (("2-album", 70, 340), ("1-library", 560, 190), ("3-now", 2800, 190), ("4-queue", 3290, 340)):
        im = _phone(im, shots[n], x, y, 480, 46)
    icon, mask = _icon(230)
    im.paste(icon, (1150, 575), mask)
    d = ImageDraw.Draw(im)
    f = _fit("Polycarbonate", True, 2700 - 1440, 200)
    d.text((1440, 690), "Polycarbonate", font=f, fill=WHITE, anchor="lm")
    f = _fit("Your music library, played from your own server", False, 2700 - 1150, 90)
    d.text((1150, 960), "Your music library, played from your own server", font=f, fill=GREY, anchor="lm")
    os.makedirs(os.path.join(out, "ios-header"), exist_ok=True)
    im.convert("RGB").save(os.path.join(out, "ios-header", "header-3840x1646.png"), optimize=True)
    print("ios-header", (W, H))

    # Search results: 3840x2560, safe area 2168x1030 at (836, 765).
    W, H = 3840, 2560
    im = background((W, H), tint).convert("RGBA")
    pw = 470  # (a capture this wide is 1021 tall: inside the safe area's 1030)
    for n, x in (("5-playlists", 190), ("3-now", 2010), ("1-library", 2520), ("4-queue", 3180)):
        im = _phone(im, shots[n], x, 770, pw, 44)
    icon, mask = _icon(210)
    im.paste(icon, (880, 850), mask)
    d = ImageDraw.Draw(im)
    f = _fit("Polycarbonate", True, 1900 - 880, 180)
    d.text((880, 1230), "Polycarbonate", font=f, fill=WHITE, anchor="lm")
    for i, line in enumerate(("Your music library,", "played from your own server")):
        d.text((884, 1440 + i * 110), line, font=_fit("played from your own server", False, 1900 - 884, 84), fill=GREY, anchor="lm")
    os.makedirs(os.path.join(out, "ios-search"), exist_ok=True)
    im.convert("RGB").save(os.path.join(out, "ios-search", "search-3840x2560.png"), optimize=True)
    print("ios-search", (W, H))


if __name__ == "__main__":
    main()
