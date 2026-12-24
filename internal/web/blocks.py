"""Makes assets/blocks.ttf: python3 blocks.py (needs fonttools).

A terminal's lines and blocks (U+2500 to U+259F) have to touch the ones beside,
above and below. Those of a normal font often don't, since rows are higher than
its letters and cells aren't a whole number of pixels wide. These reach a little
out of their cell at each side, and far out of it above and below, where xterm.js
cuts off what is outside the row.
"""
import math
import pathlib
import re
import unicodedata

from fontTools.fontBuilder import FontBuilder
from fontTools.pens.ttGlyphPen import TTGlyphPen

# In thousandths of the font's size. The cell is the one of DejaVu Sans Mono.
WIDTH, HEIGHT, BOTTOM = 602, 1165, -236
X, Y, TOP = WIDTH / 2, BOTTOM + HEIGHT / 2, BOTTOM + HEIGHT
BESIDE, ABOVE = 80, 200  # how far they reach out: a pixel at the usual size closes a seam
WEST, EAST, SOUTH, NORTH = -BESIDE, WIDTH + BESIDE, BOTTOM - ABOVE, TOP + ABOVE
LIGHT, HEAVY, GAP = 78, 156, 80  # GAP: from the middle to each of two lines
SIDES = {"LEFT": (-1, 0), "RIGHT": (1, 0), "UP": (0, 1), "DOWN": (0, -1)}


def box(x1, y1, x2, y2):
    x1, x2, y1, y2 = min(x1, x2), max(x1, x2), min(y1, y2), max(y1, y2)
    return [(x1, y1), (x1, y2), (x2, y2), (x2, y1)]


def band(points, thick):
    """A line of this thickness along the points."""
    left, right = [], []
    for i, (x, y) in enumerate(points):
        (ax, ay), (bx, by) = points[max(0, i - 1)], points[min(len(points) - 1, i + 1)]
        n = math.hypot(bx - ax, by - ay)
        dx, dy = (by - ay) / n * thick / 2, (bx - ax) / n * thick / 2
        left.append((x - dx, y + dy))
        right.append((x + dx, y - dy))
    return left + right[::-1]


def arms(name):
    """The four sides that a line goes to, and its weight there."""
    out, weight = {}, None
    for part in name.split(" AND "):
        words = part.split()
        weight = next((w for w in words if w in ("LIGHT", "HEAVY", "SINGLE", "DOUBLE")), weight)
        for w in words:
            for side in {"HORIZONTAL": ("LEFT", "RIGHT"), "VERTICAL": ("UP", "DOWN")}.get(w, (w,)):
                if side in SIDES:
                    out[side] = "LIGHT" if weight == "SINGLE" else weight
    return out


def lines(name):
    sides, shapes = arms(name), []
    for side, weight in sides.items():
        dx, dy = SIDES[side]
        across = ("UP", "DOWN") if dx else ("RIGHT", "LEFT")  # at +1 and at -1
        there = [sides.get(s) for s in across]
        opposite = sides.get({"LEFT": "RIGHT", "RIGHT": "LEFT", "UP": "DOWN", "DOWN": "UP"}[side])
        thick = HEAVY if weight == "HEAVY" else LIGHT
        for at in (1, -1) if weight == "DOUBLE" else (0,):
            # Where it starts, seen from the middle towards its side.
            start = -max([HEAVY if t == "HEAVY" else LIGHT for t in there if t] or [0]) / 2
            if "DOUBLE" in there:
                near = there[0 if at > 0 else 1] == "DOUBLE" if at else all(there)
                if near:
                    start = GAP - LIGHT / 2
                elif not opposite:
                    start = -GAP - LIGHT / 2
            if dx:
                shapes.append(box(X + dx * start, Y + at * GAP - thick / 2, EAST if dx > 0 else WEST, Y + at * GAP + thick / 2))
            else:
                shapes.append(box(X + at * GAP - thick / 2, Y + dy * start, X + at * GAP + thick / 2, NORTH if dy > 0 else SOUTH))
    return shapes


def dashes(name):
    n = {"DOUBLE": 2, "TRIPLE": 3, "QUADRUPLE": 4}[re.search(r"(\w+) DASH", name)[1]]
    thick, shapes = HEAVY if "HEAVY" in name else LIGHT, []
    for i in range(n):
        if "HORIZONTAL" in name:
            shapes.append(box(WIDTH * (i + 0.2) / n, Y - thick / 2, WIDTH * (i + 0.8) / n, Y + thick / 2))
        else:
            shapes.append(box(X - thick / 2, BOTTOM + HEIGHT * (i + 0.2) / n, X + thick / 2, BOTTOM + HEIGHT * (i + 0.8) / n))
    return shapes


def arc(name):
    (_, dy), (dx, _) = (SIDES[w] for w in re.search(r"ARC (\w+) AND (\w+)", name).groups())
    r = X * 0.9
    turn = [(X + dx * r * (1 - math.cos(a)), Y + dy * r * (1 - math.sin(a))) for a in (math.pi / 2 * i / 12 for i in range(13))]
    return [band([(X, NORTH if dy > 0 else SOUTH), *turn, (EAST if dx > 0 else WEST, Y)], LIGHT)]


def diagonal(name):
    up = band([(0, BOTTOM), (WIDTH, TOP)], LIGHT)
    down = band([(0, TOP), (WIDTH, BOTTOM)], LIGHT)
    return [up, down] if "CROSS" in name else [up] if "UPPER RIGHT TO LOWER LEFT" in name else [down]


def shade(level):
    """Dots on a grid of 8 by 16, in every fourth, second or all but every fourth place."""
    on = {1: lambda c, r: r % 2 == 0 and (c + r) % 4 == 0, 2: lambda c, r: (c + r) % 2 == 0, 3: lambda c, r: not (r % 2 == 0 and (c + r) % 4 == 0)}[level]
    w, h, shapes = WIDTH / 8, HEIGHT / 16, []
    for r in range(-2, 18):
        c = 0
        while c < 8:
            n = c
            while n < 8 and on(n, r):
                n += 1
            if n > c:
                shapes.append(box(c * w, BOTTOM + r * h, n * w, BOTTOM + (r + 1) * h))
            c = max(n, c + 1)
    return shapes


def block(code):
    if 0x2581 <= code <= 0x2588:
        n = code - 0x2580
        return [box(WEST, SOUTH, EAST, NORTH if n == 8 else BOTTOM + HEIGHT * n / 8)]
    if 0x2589 <= code <= 0x258F:
        return [box(WEST, SOUTH, WIDTH * (0x2590 - code) / 8, NORTH)]
    if 0x2591 <= code <= 0x2593:
        return shade(code - 0x2590)
    quarter = {"UPPER LEFT": (WEST, Y, X, NORTH), "UPPER RIGHT": (X, Y, EAST, NORTH), "LOWER LEFT": (WEST, SOUTH, X, Y), "LOWER RIGHT": (X, SOUTH, EAST, Y)}
    whole = {0x2580: (WEST, Y, EAST, NORTH), 0x2590: (X, SOUTH, EAST, NORTH), 0x2594: (WEST, TOP - HEIGHT / 8, EAST, NORTH), 0x2595: (WIDTH * 7 / 8, SOUTH, EAST, NORTH)}
    if code in whole:
        return [box(*whole[code])]
    found = [q for q in quarter if q in unicodedata.name(chr(code))]
    # Quarters side by side are one shape, so that there is no seam between them.
    out = [box(*quarter[q]) for q in found]
    for a, b in (("UPPER LEFT", "UPPER RIGHT"), ("LOWER LEFT", "LOWER RIGHT"), ("UPPER LEFT", "LOWER LEFT"), ("UPPER RIGHT", "LOWER RIGHT")):
        if a in found and b in found:
            p, q = quarter[a], quarter[b]
            out.append(box(min(p[0], q[0]), min(p[1], q[1]), max(p[2], q[2]), max(p[3], q[3])))
    return out


def shapes(code):
    name = unicodedata.name(chr(code))
    if code >= 0x2580:
        return block(code)
    for word, draw in (("DASH", dashes), ("ARC", arc), ("DIAGONAL", diagonal)):
        if word in name:
            return draw(name)
    return lines(name)


def glyph(contours):
    pen = TTGlyphPen(None)
    for points in contours:
        points = [(round(x), round(y)) for x, y in points]
        if sum(a[0] * b[1] - b[0] * a[1] for a, b in zip(points, points[1:] + points[:1])) > 0:
            points.reverse()  # all the same way round, or overlaps would be holes
        pen.moveTo(points[0])
        for p in points[1:]:
            pen.lineTo(p)
        pen.closePath()
    return pen.glyph()


codes = range(0x2500, 0x25A0)
names = {c: f"uni{c:04X}" for c in codes}
font = FontBuilder(1000, isTTF=True)
font.setupGlyphOrder([".notdef", *names.values()])
font.setupCharacterMap(names)
font.setupGlyf({".notdef": glyph([]), **{names[c]: glyph(shapes(c)) for c in codes}})
glyf = font.font["glyf"]
font.setupHorizontalMetrics({n: (WIDTH, getattr(glyf[n], "xMin", 0)) for n in font.font.getGlyphOrder()})
font.setupHorizontalHeader(ascent=TOP, descent=BOTTOM)
font.setupNameTable({"familyName": "abgen blocks", "styleName": "Regular"})
font.setupOS2(sTypoAscender=TOP, sTypoDescender=BOTTOM, usWinAscent=NORTH, usWinDescent=-SOUTH)
font.setupPost(isFixedPitch=1)
font.font["head"].created = font.font["head"].modified = 3880915200  # the same file each time
font.font.recalcTimestamp = False
font.save(pathlib.Path(__file__).parent / "assets/blocks.ttf")
