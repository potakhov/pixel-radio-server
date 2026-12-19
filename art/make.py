# Pixel Radio's art: every app icon and in-app picture of Pixel, made from the sources in this folder.
#
#   pixel-napping.png, pixel-listening.png, pixel-curious.png   the renders (1254 px, on navy): Pixel's three moods;
#                                                               listening is the logo and the app icon; napping
#                                                               only says "paused"
#   pixel-small.svg, pixel-small-mono.svg                      "emoji Pixel", for sizes too small for a render and for
#                                                               places a platform wants in one colour
#
#   cd art && uv run --no-project --with numpy --with scipy --with pillow --with resvg-py --with fonttools --with brotli python make.py
#
# Writes into this repository's internal/web/static and into sibling checkouts of pixel-radio-website (the site) and
# pixel-radio-apps (the four apps), see below; run it again after changing a source. The design is the
# "Pixel Radio — brand & apps" design canvas.
import io, json, math, shutil
from pathlib import Path

import numpy as np
import resvg_py
from fontTools.ttLib import TTFont
from PIL import Image, ImageDraw, ImageFilter, ImageFont
from scipy import ndimage

ART = Path(__file__).resolve().parent
ROOT = ART.parent.parent  # the folder holding the three checkouts side by side
REPOS = ("pixel-radio-server", "pixel-radio-website", "pixel-radio-apps")
if missing := [r for r in REPOS if not (ROOT / r).is_dir()]:
    raise SystemExit(f"make.py writes into all three repositories: check out {', '.join(missing)} next to {ART.parent.name}")
NAVY_HI, NAVY = (0x2B, 0x42, 0x90), (0x1D, 0x2C, 0x5C)  # icon tile: a soft glow behind the head



def webfont(family: str, size: int, wght: float | None = None) -> ImageFont.FreeTypeFont:
    """One of the website's fonts (its latin woff2, made a plain font in memory), at a size and weight."""
    [path] = [p for p in (ROOT / "pixel-radio-website/fonts").glob(f"{family}-latin-*.woff2") if "-latin-ext-" not in p.name]
    font = TTFont(path)
    font.flavor = None
    buf = io.BytesIO()
    font.save(buf)
    buf.seek(0)
    f = ImageFont.truetype(buf, size)
    if wght:
        f.set_variation_by_axes([wght])
    return f


def banner(icon: Image.Image, w: int = 1200, h: int = 630) -> Image.Image:
    """The link preview (1200 x 630) and Google Play's feature graphic (1024 x 500): the wordmark and the site's
    headline on the left, Pixel's tile on the right, on the page's midnight. Laid out for 630 high and scaled to h,
    the tile kept at the same distance from the right edge."""
    MIDNIGHT, TEXT, MUTED, ACCENT = (0x0C, 0x12, 0x22), (0xEE, 0xF1, 0xF8), (0x9B, 0xA7, 0xC2), (0xFF, 0x8A, 0x3D)
    k = h / 630
    def v(n: float) -> int:
        return round(n * k)
    right = w - v(1200 - 650)  # the tile's left edge
    og = Image.new("RGBA", (w, h), MIDNIGHT + (255,))
    glow = Image.new("RGBA", og.size, (0, 0, 0, 0))
    ImageDraw.Draw(glow).ellipse([right - v(90), v(20), right + v(590), v(610)], fill=(0x2B, 0x42, 0x90, 70))
    og.alpha_composite(glow.filter(ImageFilter.GaussianBlur(v(90))))
    og.alpha_composite(tile(icon, v(470), radius=v(470) * 0.22), (right, v(80)))
    d = ImageDraw.Draw(og)
    x, room = v(80), v(530)

    mark = webfont("Nunito", v(46))
    d.text((x, v(128)), "Pixel", font=mark, fill=TEXT, anchor="ls")
    d.text((x + d.textlength("Pixel", font=mark), v(128)), "Radio", font=mark, fill=ACCENT, anchor="ls")

    lines = [("Radio made", TEXT), ("from the music", TEXT), ("you own.", ACCENT)]
    size = v(76)
    while max(d.textlength(t, font=webfont("Nunito", size)) for t, _ in lines) > room:
        size -= 2
    head = webfont("Nunito", size)
    y = v(238)
    for t, color in lines:
        d.text((x, y), t, font=head, fill=color, anchor="ls")
        y += round(size * 1.06)

    mono, gap = webfont("JetBrainsMono", v(18), 500), 2.6 * k
    cx = x
    for ch in "SELF-HOSTED \u00b7 OPEN SOURCE \u00b7 FREE APPS":
        d.text((cx, v(500)), ch, font=mono, fill=MUTED, anchor="ls")
        cx += d.textlength(ch, font=mono) + gap
    return og.convert("RGB")


def cutout(src: Path) -> Image.Image:
    """Pixel without the navy: a blue key, where background is the blue that touches the border or fills a big hole
    (under the headband); small blue reflections on the headphones stay."""
    a = np.asarray(Image.open(src).convert("RGB")).astype(np.float32)
    r, g, b = a[..., 0], a[..., 1], a[..., 2]
    score = b - np.maximum(r, g)  # navy ~45-75; fur, metal and black < 25
    alpha = np.clip((40.0 - score) / 18.0, 0, 1)
    lab, n = ndimage.label(score > 30)
    border = set(np.unique(np.concatenate([lab[0], lab[-1], lab[:, 0], lab[:, -1]]))) - {0}
    sizes = ndimage.sum(score > 30, lab, range(1, n + 1))
    bg = np.zeros(n + 1, bool)
    for i in range(1, n + 1):
        bg[i] = i in border or sizes[i - 1] > 900
    near = ndimage.binary_dilation(bg[lab], iterations=6)
    alpha = np.where(near, alpha, 1.0)
    # take out the navy that the soft edges carry
    navy = np.array([20, 40, 88], np.float32)
    fg = np.where(alpha[..., None] > 0.02, (a - (1 - alpha[..., None]) * navy) / np.maximum(alpha, 1e-3)[..., None], a)
    fg = np.clip(fg, 0, 255)
    edge = (alpha > 0.02) & (alpha < 0.98)
    fg[..., 2] = np.where(edge, np.minimum(fg[..., 2], np.maximum(fg[..., 0], fg[..., 1]) * 1.02 + 6), fg[..., 2])
    img = Image.fromarray(np.dstack([fg, alpha * 255]).astype(np.uint8), "RGBA")
    img.putalpha(img.getchannel("A").filter(ImageFilter.GaussianBlur(0.6)))
    return img


def svg(path: Path, px: int, color: str | None = None) -> Image.Image:
    text = path.read_text(encoding="utf-8")
    if color:
        text = text.replace("#000000", color)
    data = resvg_py.svg_to_bytes(svg_string=text, width=px, height=px)
    return Image.open(io.BytesIO(bytes(data))).convert("RGBA")


def fit(img: Image.Image, w: float) -> Image.Image:
    w = max(1, round(w))
    return img.resize((w, w), Image.LANCZOS)


def glow(s: int) -> Image.Image:
    """The icon tile's background: navy with a lighter glow behind Pixel's head (as the canvas's radial gradient)."""
    y, x = np.mgrid[0:s, 0:s].astype(np.float32) + 0.5
    t = np.clip(np.hypot(x - s * 0.5, y - s * 0.38) / (s * 0.51), 0, 1)[..., None]
    rgb = np.array(NAVY_HI) * (1 - t) + np.array(NAVY) * t
    return Image.fromarray(np.dstack([rgb, np.full((s, s, 1), 255)]).astype(np.uint8), "RGBA")


def tile(cat: Image.Image, s: int, radius: float = 0) -> Image.Image:
    """Pixel on the night-blue tile, as on the canvas: the render 76% of the tile wide, a little above centre."""
    out = glow(s)
    c = fit(cat, s * 0.76)
    out.alpha_composite(c, (round(s * 0.12), round(s * 0.141)))
    if radius:
        mask = Image.new("L", (s * 4, s * 4), 0)
        ImageDraw.Draw(mask).rounded_rectangle([0, 0, s * 4 - 1, s * 4 - 1], radius=radius * 4, fill=255)
        out.putalpha(mask.resize((s, s), Image.LANCZOS))
    return out


def save(img: Image.Image, rel: str, **kw):
    p = ROOT / rel
    p.parent.mkdir(parents=True, exist_ok=True)
    img.save(p, **kw)
    print(rel)


def imageset(img: Image.Image, rel_dir: str, name: str):
    """An Xcode image set holding one PNG, drawn at any size by the views."""
    save(img, f"{rel_dir}/{name}.imageset/{name}.png")
    (ROOT / rel_dir / f"{name}.imageset" / "Contents.json").write_text(json.dumps(
        {"images": [{"idiom": "universal", "filename": f"{name}.png"}], "info": {"author": "xcode", "version": 1}}, indent=2) + "\n", newline="\n")


moods = {m: cutout(ART / f"pixel-{m}.png") for m in ("napping", "listening", "curious")}
small, mono = ART / "pixel-small.svg", ART / "pixel-small-mono.svg"
icon = moods["listening"]  # the logo and every app icon

# --- web -------------------------------------------------------------------------------------------------------
for m, img in moods.items():
    save(fit(img, 512), f"pixel-radio-server/internal/web/static/pixel-{m}.webp", quality=88, method=6)
shutil.copy(small, ROOT / "pixel-radio-server/internal/web/static/favicon.svg"); print("pixel-radio-server/internal/web/static/favicon.svg")
save(tile(icon, 180).convert("RGB"), "pixel-radio-server/internal/web/static/apple-touch-icon.png")

# --- the website (pixel-radio-website, pixel-radio.app): Pixel's moods, the icons, the link-preview card ----------
for m, img in moods.items():
    save(fit(img, 720), f"pixel-radio-website/img/pixel-{m}.webp", quality=86, method=6)
shutil.copy(small, ROOT / "pixel-radio-website/favicon.svg"); print("pixel-radio-website/favicon.svg")
save(tile(icon, 180).convert("RGB"), "pixel-radio-website/apple-touch-icon.png")
save(tile(icon, 512, radius=512 * 0.22), "pixel-radio-website/img/icon-512.png")
save(banner(icon), "pixel-radio-website/img/og.png")
# Google Play: the feature graphic, and the store icon (opaque and square: Play rounds it)
save(banner(icon, 1024, 500), "pixel-radio-apps/android/store/feature-graphic.png")
save(tile(icon, 512).convert("RGB"), "pixel-radio-apps/android/store/icon-512.png")

# --- iOS (and CarPlay): the store icon is opaque and square; iOS rounds it ----------------------------------------
save(tile(icon, 1024).convert("RGB"), "pixel-radio-apps/ios/Radio/Assets.xcassets/AppIcon.appiconset/icon-1024.png")
for m, img in moods.items():
    imageset(fit(img, 600), "pixel-radio-apps/ios/Radio/Assets.xcassets", f"Pixel{m.title()}")

# --- macOS: the tile inset on Apple's grid with its own shadow; emoji Pixel at 16 and 32 px -------------------------
N = 1024
mac = Image.new("RGBA", (N, N), (0, 0, 0, 0))
sh = Image.new("RGBA", (N, N), (0, 0, 0, 0))
ImageDraw.Draw(sh).rounded_rectangle([100, 112, 924, 936], radius=185, fill=(8, 12, 30, 110))
mac.alpha_composite(sh.filter(ImageFilter.GaussianBlur(14)))
mac.alpha_composite(tile(icon, 824, radius=185), (100, 100))
icons = []
for pt in (16, 32, 128, 256, 512):
    for scale in (1, 2):
        px = pt * scale
        name = f"icon_{pt}x{pt}{'@2x' if scale == 2 else ''}.png"
        if px <= 32:
            im = Image.new("RGBA", (px, px), (0, 0, 0, 0))
            im.alpha_composite(svg(small, round(px * 0.94)), (round(px * 0.03), round(px * 0.03)))
        else:
            im = mac.resize((px, px), Image.LANCZOS)
        save(im, f"pixel-radio-apps/macos/Radio/Assets.xcassets/AppIcon.appiconset/{name}")
        icons.append({"idiom": "mac", "size": f"{pt}x{pt}", "scale": f"{scale}x", "filename": name})
(ROOT / "pixel-radio-apps/macos/Radio/Assets.xcassets/AppIcon.appiconset/Contents.json").write_text(
    json.dumps({"images": icons, "info": {"author": "xcode", "version": 1}}, indent=2) + "\n", newline="\n")
for m in ("napping", "listening"):
    for cat in ("pixel-radio-apps/macos/Radio/Assets.xcassets", "pixel-radio-apps/macos/RadioWidget/Assets.xcassets"):
        imageset(fit(moods[m], 400), cat, f"Pixel{m.title()}")
wc = ROOT / "pixel-radio-apps/macos/RadioWidget/Assets.xcassets/Contents.json"
wc.write_text(json.dumps({"info": {"author": "xcode", "version": 1}}, indent=2) + "\n", newline="\n")

# --- Android: adaptive icon layers (108 dp, the launcher shows the middle 72), themed and notification icons -------
RES = "pixel-radio-apps/android/app/src/main/res"
for q, k in (("mdpi", 1), ("hdpi", 1.5), ("xhdpi", 2), ("xxhdpi", 3), ("xxxhdpi", 4)):
    s = round(108 * k)
    fg = Image.new("RGBA", (s, s), (0, 0, 0, 0))
    fg.alpha_composite(fit(icon, 53.8 * k), (round(27.1 * k), round(28.7 * k)))
    save(fg, f"{RES}/mipmap-{q}/ic_launcher_foreground.png")
    mo = Image.new("RGBA", (s, s), (0, 0, 0, 0))
    mo.alpha_composite(svg(mono, round(44 * k), "#ffffff"), (round(32 * k), round(32 * k)))
    save(mo, f"{RES}/mipmap-{q}/ic_launcher_monochrome.png")
    n = round(24 * k)
    no = Image.new("RGBA", (n, n), (0, 0, 0, 0))
    no.alpha_composite(svg(mono, round(23 * k), "#ffffff"), (round(0.5 * k), round(0.5 * k)))
    save(no, f"{RES}/drawable-{q}/media3_notification_small_icon.png")
for m, img in moods.items():
    save(fit(img, 512), f"{RES}/drawable-nodpi/pixel_{m}.webp", quality=88, method=6)

# --- Windows: radio.ico (Explorer, taskbar, window, tray) and the mini player's Pixel -------------------------------
WIN = "pixel-radio-apps/windows/Radio"
ico = []
for px in (256, 128, 64, 48, 40, 32, 24, 20, 16):
    # the render down to the taskbar's sizes (24-40 px), as other apps' full-colour icons there; emoji Pixel only for
    # the tray and the title bar (16-20 px), where the render turns to mush
    if px >= 24:
        ico.append(tile(icon, px, radius=px * 0.2))
    else:
        im = Image.new("RGBA", (px, px), (0, 0, 0, 0))
        im.alpha_composite(svg(small, px), (0, 0))
        ico.append(im)
p = ROOT / WIN / "radio.ico"
ico[0].save(p, sizes=[i.size for i in ico], append_images=ico[1:])
print(f"{WIN}/radio.ico")
for m in ("napping", "listening"):
    save(fit(moods[m], 256), f"{WIN}/pixel-{m}.png")

# --- Windows: the Microsoft Store package's logos (windows/package/Images, named in package/AppxManifest.xml) ---------------
# Start and the taskbar take Square44x44 at the scale or target size they need ("unplated": drawn as is, no tile behind
# it, so the rounded tile stays the icon as radio.ico draws it); Square150x150 and Wide310x150 are Windows 10's Start tiles;
# StoreLogo the Store's and the installer's.
PKG = "pixel-radio-apps/windows/package/Images"
def app_icon(px: int) -> Image.Image:
    if px >= 24:
        return tile(icon, px, radius=px * 0.2)
    im = Image.new("RGBA", (px, px), (0, 0, 0, 0))
    im.alpha_composite(svg(small, px), (0, 0))
    return im
for scale in (100, 125, 150, 200, 400):
    save(app_icon(round(44 * scale / 100)), f"{PKG}/Square44x44Logo.scale-{scale}.png")
for px in (16, 20, 24, 30, 32, 36, 40, 48, 60, 64, 72, 80, 96, 256):
    for alt in ("", "_altform-unplated", "_altform-lightunplated"):
        save(app_icon(px), f"{PKG}/Square44x44Logo.targetsize-{px}{alt}.png")
for scale in (100, 200):
    s = 150 * scale // 100
    save(tile(icon, s), f"{PKG}/Square150x150Logo.scale-{scale}.png")
    wide = Image.new("RGBA", (310 * scale // 100, s), NAVY + (255,))
    wide.alpha_composite(tile(icon, s), ((wide.width - s) // 2, 0))
    save(wide, f"{PKG}/Wide310x150Logo.scale-{scale}.png")
    save(app_icon(50 * scale // 100), f"{PKG}/StoreLogo.scale-{scale}.png")
# the Store listing's square logo (Partner Center → Store listing → Store logos, 1:1 box art)
save(tile(icon, 2160), "pixel-radio-apps/windows/store/logo-2160.png")
