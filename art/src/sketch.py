"""A tiny hand-drawn SVG toolkit. Text becomes outlines, because GitHub does
not load fonts in SVG images. The jitter is seeded, so output is stable."""
import math
import pathlib
import random

from fontTools.pens.svgPathPen import SVGPathPen
from fontTools.ttLib import TTFont

HERE = pathlib.Path(__file__).parent
FONT = TTFont(HERE / "font" / "PatrickHand-Regular.ttf")
GLYPHS, CMAP, UPM = FONT.getGlyphSet(), FONT.getBestCmap(), FONT["head"].unitsPerEm

INK, MUTED = "#22272e", "#5c6570"
# (stroke, fill): the colours mean the same in every drawing.
FOX = ("#d9480f", "#ffe5d6")      # tailfix
YOU = ("#1c62b8", "#dbe9fa")      # people
BAD = ("#c0322b", "#fbdcd9")      # errors
GOOD = ("#23834a", "#dcf1e3")     # fixes
WORLD = ("#6b45b0", "#ebe3f8")    # services outside tailfix
NOTE = ("#96700a", "#fdf0c4")     # issues, limits and safety
PLAIN = ("#3d444d", "#ffffff")


class Drawing:
    def __init__(self, name, height, label, width=1000):
        self.name, self.w, self.h, self.label = name, width, height, label
        self.out, self.glyphs, self.clips = [], {}, 0
        self.rnd = random.Random(name)

    def j(self, amount=1.1):
        return self.rnd.uniform(-amount, amount)

    # --- strokes
    def _seg(self, x1, y1, x2, y2, first):
        bow = min(math.hypot(x2 - x1, y2 - y1) / 120, 2)
        mx, my = (x1 + x2) / 2 + self.j(bow), (y1 + y2) / 2 + self.j(bow)
        head = f"M{x1 + self.j(.7):.1f} {y1 + self.j(.7):.1f}" if first else ""
        return head + f"Q{mx:.1f} {my:.1f} {x2 + self.j(.7):.1f} {y2 + self.j(.7):.1f}"

    def path(self, d, color=INK, width=2, dash=""):
        extra = f' stroke-dasharray="{dash}"' if dash else ""
        self.out.append(f'<path d="{d}" fill="none" stroke="{color}" stroke-width="{width}" stroke-linecap="round" stroke-linejoin="round"{extra}/>')

    def line(self, pts, color=INK, width=2, dash="", twice=True):
        for _ in range(1 if dash or not twice else 2):
            self.path("".join(self._seg(*a, *b, i == 0) for i, (a, b) in enumerate(zip(pts, pts[1:]))), color, width, dash)

    def shape(self, pts, style, hatch=False, width=2, dash=""):
        stroke, fill = style
        d = "M" + "L".join(f"{x:.1f} {y:.1f}" for x, y in pts) + "Z"
        self.out.append(f'<path d="{d}" fill="{fill}"/>')
        if hatch:
            self.clips += 1
            xs, ys = [p[0] for p in pts], [p[1] for p in pts]
            size, lines, x = max(ys) - min(ys), "", min(xs) - (max(ys) - min(ys))
            while x < max(xs):
                lines += f"M{x + self.j():.1f} {min(ys):.1f}L{x + size + self.j():.1f} {max(ys):.1f}"
                x += 8
            self.out.append(f'<clipPath id="c{self.clips}"><path d="{d}"/></clipPath><path clip-path="url(#c{self.clips})" d="{lines}" stroke="{stroke}" stroke-width="1" opacity=".22"/>')
        self.line([*pts, pts[0]], stroke, width, dash)

    def rect(self, x, y, w, h, style=PLAIN, hatch=False, width=2, dash="", r=9):
        pts = []
        for cx, cy, a in ((x + w - r, y + r, -90), (x + w - r, y + h - r, 0), (x + r, y + h - r, 90), (x + r, y + r, 180)):
            pts += [(cx + r * math.cos(math.radians(a + s)), cy + r * math.sin(math.radians(a + s))) for s in (0, 45, 90)]
        self.shape(pts, style, hatch, width, dash)

    def circle(self, x, y, r, style=PLAIN, hatch=False, width=2):
        n = 18
        self.shape([(x + r * math.cos(2 * math.pi * i / n), y + r * math.sin(2 * math.pi * i / n)) for i in range(n)], style, hatch, width)

    def dot(self, x, y, r, color=INK):
        self.out.append(f'<circle cx="{x}" cy="{y}" r="{r}" fill="{color}"/>')

    def arrow(self, *pts, color=INK, width=2, dash=""):
        self.line(pts, color, width, dash)
        (x1, y1), (x2, y2) = pts[-2:]
        a = math.atan2(y2 - y1, x2 - x1)
        for s in (2.6, -2.6):
            self.line([(x2, y2), (x2 + 12 * math.cos(a + s), y2 + 12 * math.sin(a + s))], color, width)

    # --- text
    def width_of(self, s, size):
        return sum(GLYPHS[CMAP[ord(c)]].width for c in s) * size / UPM

    def text(self, x, y, s, size=20, color=INK, anchor="middle"):
        for row, part in enumerate(s.split("\n")):
            px = x - {"middle": .5, "end": 1, "start": 0}[anchor] * self.width_of(part, size)
            k, uses, adv = size / UPM, "", 0
            for c in part:
                name = CMAP[ord(c)]
                if name not in self.glyphs:
                    pen = SVGPathPen(GLYPHS, ntos=lambda v: f"{v:.0f}")
                    GLYPHS[name].draw(pen)
                    self.glyphs[name] = (f"g{ord(c):x}", pen.getCommands())
                if self.glyphs[name][1]:
                    uses += f'<use href="#{self.glyphs[name][0]}" x="{adv}"/>'
                adv += GLYPHS[name].width
            self.out.append(f'<g transform="translate({px:.1f} {y + row * size * 1.28:.1f}) scale({k:.5f} {-k:.5f})" fill="{color}">{uses}</g>')

    # --- characters and icons, centred on (x, y)
    def fox(self, x, y, s=1.0, mood="happy", tail=True):
        p = lambda pts: [(x + a * s, y + b * s) for a, b in pts]
        white = (FOX[0], "#ffffff")
        if tail:
            self.shape(p([(16, 62), (40, 66), (58, 52), (62, 30), (54, 12), (46, 26), (38, 38), (18, 44)]), FOX, True)
            self.shape(p([(54, 12), (62, 30), (57, 34), (49, 22)]), white, width=1.5)
        self.shape(p([(-15, 26), (15, 26), (22, 68), (-22, 68)]), FOX, True)
        self.shape(p([(-7, 30), (7, 30), (0, 50)]), white, width=1.5)
        self.shape(p([(-36, -42), (-14, -24), (14, -24), (36, -42), (38, -6), (0, 32), (-38, -6)]), FOX, True, 2.4)
        self.shape(p([(-37, -5), (-12, 2), (0, 32)]), white, width=1.5)
        self.shape(p([(37, -5), (12, 2), (0, 32)]), white, width=1.5)
        for e in (-13, 13):
            self.dot(x + e * s, y - 6 * s, 3.4 * s)
        self.dot(x, y + 29 * s, 4.4 * s)
        if mood == "think":
            self.line(p([(-19, -15), (-9, -13)]), INK, 1.6)
            self.line(p([(9, -15), (19, -17)]), INK, 1.6)

    def person(self, x, y, s=1.0):
        self.shape([(x + a * s, y + b * s) for a, b in ((-26, 50), (-24, 24), (-12, 14), (12, 14), (24, 24), (26, 50))], YOU, True)
        self.circle(x, y - 8 * s, 18 * s, YOU, True)
        for e in (-6, 6):
            self.dot(x + e * s, y - 11 * s, 2.4 * s)
        self.path(f"M{x - 7 * s} {y - 3 * s}Q{x} {y + 5 * s} {x + 7 * s} {y - 3 * s}", INK, 1.8)

    def server(self, x, y, s=1.0, style=WORLD):
        for i in range(3):
            self.rect(x - 32 * s, y + (-34 + 24 * i) * s, 64 * s, 21 * s, style, True, r=4)
            self.dot(x - 21 * s, y + (-23.5 + 24 * i) * s, 2.6 * s, style[0])
            self.line([(x - 8 * s, y + (-23.5 + 24 * i) * s), (x + 22 * s, y + (-23.5 + 24 * i) * s)], style[0], 1.6)

    def database(self, x, y, s=1.0, style=WORLD):
        n = 14
        arc = lambda cy, a, b: [(x + 26 * s * math.cos(math.radians(a + (b - a) * i / n)), cy + 8 * s * math.sin(math.radians(a + (b - a) * i / n))) for i in range(n + 1)]
        self.shape(arc(y - 20 * s, 180, 360) + arc(y + 22 * s, 0, 180), style, True)
        self.line(arc(y - 20 * s, 0, 180), style[0], 1.8)
        self.line(arc(y + 1 * s, 0, 180), style[0], 1.4)

    def page(self, x, y, s=1.0, style=PLAIN, rows=4):
        self.shape([(x + a * s, y + b * s) for a, b in ((-20, -27), (9, -27), (21, -14), (21, 27), (-20, 27))], style)
        for i in range(rows):
            self.line([(x - 12 * s, y + (-13 + 10 * i) * s), (x + (13 if i % 2 else 7) * s, y + (-13 + 10 * i) * s)], style[0], 1.6)

    def lens(self, x, y, s=1.0, color=INK):
        self.circle(x, y, 13 * s, (color, "#ffffff"), width=2.4)
        self.line([(x + 9 * s, y + 9 * s), (x + 24 * s, y + 24 * s)], color, 4)

    def shield(self, x, y, s=1.0, style=NOTE):
        self.shape([(x + a * s, y + b * s) for a, b in ((0, -22), (19, -14), (17, 6), (0, 22), (-17, 6), (-19, -14))], style, True)
        self.check(x, y, .8 * s, style[0])

    def check(self, x, y, s=1.0, color=GOOD[0]):
        self.line([(x - 9 * s, y), (x - 2 * s, y + 8 * s), (x + 11 * s, y - 9 * s)], color, 3)

    def cross(self, x, y, s=1.0, color=BAD[0]):
        self.line([(x - 8 * s, y - 8 * s), (x + 8 * s, y + 8 * s)], color, 3)
        self.line([(x + 8 * s, y - 8 * s), (x - 8 * s, y + 8 * s)], color, 3)

    def spark(self, x, y, s=1.0, color=WORLD[0]):
        for a in range(0, 180, 45):
            dx, dy = 15 * s * math.cos(math.radians(a)), 15 * s * math.sin(math.radians(a))
            self.line([(x - dx, y - dy), (x + dx, y + dy)], color, 3)

    def bubble(self, x, y, w, h, s, style, size=19, tip=(0, 16)):
        self.rect(x - w / 2, y - h / 2, w, h, style)
        self.shape([(x + tip[0] - 7, y + h / 2 - 1), (x + tip[0] + 7, y + h / 2 - 1), (x + tip[0], y + h / 2 + tip[1])], style, width=1.8)
        self.out.append(f'<rect x="{x + tip[0] - 7}" y="{y + h / 2 - 4}" width="14" height="5" fill="{style[1]}"/>')
        self.text(x, y + size * .32, s, size, style[0])

    def badge(self, x, y, n):
        self.circle(x, y, 15)
        self.text(x, y + 6, str(n), 19)

    def tag(self, x, y, s, style, size=18):
        w = self.width_of(s, size) + 26
        self.rect(x, y, w, 32, style, r=8)
        self.text(x + w / 2, y + 22, s, size)
        return x + w

    def save(self):
        defs = "".join(f'<path id="{i}" d="{d}"/>' for i, d in self.glyphs.values() if d)
        body = "\n".join(self.out)
        (HERE.parent / f"{self.name}.svg").write_text(
            f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {self.w} {self.h}" role="img" aria-label="{self.label}">'
            f'<defs>{defs}</defs>\n<rect width="{self.w}" height="{self.h}" rx="14" fill="#fcfcf8"/>\n{body}\n</svg>\n')
