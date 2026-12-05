"""Text on the screen, by its words (Link automations step 1, 2026-12-05).

The owner: "use openvibe.link in order to leverage the person's computer automations … like we have on our desktop".
An agent that can read where "Save" is clicks the word, not a guessed pixel. tesseract reads a screenshot (stdin, TSV
out, nothing written to disk); its words are joined into lines by position; a query matches a run of words in one line
(case and punctuation ignored, small misreads forgiven). Boxes are in the screenshot's own pixels, so a click sends them
with the screenshot's width and height and the plugin scales them to the screen like any other point.
"""
import difflib
import re
import shutil
import subprocess

MAX_QUERY = 200
MAX_MATCHES = 20
_WORD = re.compile(r"[\w]+", re.UNICODE)


class OcrError(Exception):
    pass


def available(which=shutil.which):
    return bool(which("tesseract"))


def _norm(text):
    return " ".join(_WORD.findall(str(text).lower()))


def _variants(image):
    """The picture as tesseract reads it best: as it is (dark words on light), and (with Pillow) the words lighter than
    what is around them drawn black on white: light words on a dark theme or a coloured button. Tesseract alone misses
    those (a white "Save" on a blue button read as nothing, 12-05), and inverting the whole picture does not help, as
    a large dark area around the words stops it reading them."""
    out = [bytes(image)]
    try:
        import io
        from PIL import Image, ImageChops, ImageFilter
        grey = Image.open(io.BytesIO(bytes(image))).convert("L")
        around = grey.filter(ImageFilter.BoxBlur(25))
        light = ImageChops.subtract(grey, around).point(lambda px: 0 if px > 30 else 255)
        # Words are thin strokes; the light page just outside a dark panel or button also comes out black, as a thick
        # ring, and a closed ring around words stops tesseract reading them. Remove what an opening keeps (thick black).
        thick = light.filter(ImageFilter.MaxFilter(9)).filter(ImageFilter.MinFilter(9))
        light = ImageChops.lighter(light, ImageChops.invert(thick))
        buf = io.BytesIO()
        light.save(buf, format="PNG")
        out.append(buf.getvalue())
    except Exception:   # no Pillow, or a picture it cannot open: the picture as it is
        pass
    return out


def read_words(image, timeout=25, run=subprocess.run):
    """Every word tesseract sees in an image (PNG or JPEG bytes): [{text, x, y, w, h, conf}], in the image's pixels.
    Read as it is and inverted; a word both readings found is kept once (the surer reading)."""
    if not isinstance(image, (bytes, bytearray)) or not image:
        raise OcrError("no image")
    words = []
    for pic in _variants(image):
        for wd in _read_one(pic, timeout, run):
            twin = next((k for k in words if abs(k["x"] - wd["x"]) < max(k["h"], wd["h"]) and abs(k["y"] - wd["y"]) < max(k["h"], wd["h"]) / 2), None)
            if twin is None:
                words.append(wd)
            elif wd["conf"] > twin["conf"]:
                words[words.index(twin)] = wd
    return words


def _read_one(image, timeout, run):
    try:
        # psm 11: sparse text, which is what a screen is (menus, buttons and labels scattered, not paragraphs).
        out = run(["tesseract", "stdin", "stdout", "--psm", "11", "tsv"], input=bytes(image), capture_output=True, timeout=timeout)
    except FileNotFoundError:
        raise OcrError("tesseract is not installed")
    except subprocess.TimeoutExpired:
        raise OcrError("reading the screen took longer than %d s" % timeout)
    if out.returncode != 0:
        raise OcrError("tesseract failed: %s" % (out.stderr or b"").decode("utf-8", "replace")[:200])
    return parse_tsv(out.stdout.decode("utf-8", "replace"))


def parse_tsv(tsv):
    words = []
    lines = tsv.splitlines()
    if not lines:
        return words
    head = lines[0].split("\t")
    try:
        ix = {k: head.index(k) for k in ("left", "top", "width", "height", "conf", "text")}
    except ValueError:
        return words
    for row in lines[1:]:
        cols = row.split("\t")
        if len(cols) < len(head):
            continue
        text = cols[ix["text"]].strip()
        if not text:
            continue
        try:
            conf = float(cols[ix["conf"]])
            x, y, w, h = (int(cols[ix[k]]) for k in ("left", "top", "width", "height"))
        except ValueError:
            continue
        if conf < 0 or w <= 0 or h <= 0:
            continue
        words.append({"text": text, "x": x, "y": y, "w": w, "h": h, "conf": conf})
    return words


def lines_of(words):
    """Words joined into lines: first rows (centres within 60% of a word's height: a descender moves a word's centre,
    so rows are found before order), then each row left to right, split where a gap is over two heights."""
    rows = []
    for wd in sorted(words, key=lambda d: d["y"] + d["h"] / 2.0):
        cy = wd["y"] + wd["h"] / 2.0
        for row in rows:
            if abs(row["cy"] - cy) <= 0.6 * max(row["h"], wd["h"]):
                row["words"].append(wd)
                break
        else:
            rows.append({"cy": cy, "h": wd["h"], "words": [wd]})
    lines = []
    for row in rows:
        line = []
        for wd in sorted(row["words"], key=lambda d: d["x"]):
            if line and wd["x"] - (line[-1]["x"] + line[-1]["w"]) > 2.0 * max(line[-1]["h"], wd["h"]):
                lines.append(line)
                line = []
            line.append(wd)
        lines.append(line)
    return lines


def _box(run_words):
    x0 = min(w["x"] for w in run_words)
    y0 = min(w["y"] for w in run_words)
    x1 = max(w["x"] + w["w"] for w in run_words)
    y1 = max(w["y"] + w["h"] for w in run_words)
    return x0, y0, x1 - x0, y1 - y0


def find(words, query, limit=MAX_MATCHES, cutoff=0.8):
    """The places a query is written: [{text, x, y, w, h, cx, cy, score}], best first. A match is a run of words in one
    line whose text equals the query, or is within a small misread of it (similarity at least cutoff)."""
    want = _norm(query)
    if not want:
        return []
    n = len(want.split(" "))
    found = []
    for line in lines_of(words):
        # A query's words may be one word on the screen ("ov-node-01") or a few more or fewer.
        for size in range(1, n + 2):
            for i in range(0, len(line) - size + 1):
                run_words = line[i:i + size]
                said = _norm(" ".join(w["text"] for w in run_words))
                if not said:
                    continue
                score = 1.0 if said == want else difflib.SequenceMatcher(None, said, want).ratio()
                if score < cutoff:
                    continue
                x, y, w, h = _box(run_words)
                conf = sum(wd["conf"] for wd in run_words) / len(run_words)
                raw = " ".join(wd["text"] for wd in run_words)
                # Written exactly as asked (case and all) beats the same words inside a sentence.
                exact = 0.05 if raw.strip(".,:;!?\"'()") == str(query).strip() else 0.0
                found.append({"text": raw, "x": x, "y": y, "w": w, "h": h,
                              "cx": x + w // 2, "cy": y + h // 2, "score": round(score * (0.5 + conf / 200.0) + exact, 3)})
    # One place reported once: the best of overlapping runs.
    found.sort(key=lambda m: -m["score"])
    kept = []
    for m in found:
        if any(abs(m["cx"] - k["cx"]) < max(m["w"], k["w"]) / 2 and abs(m["cy"] - k["cy"]) < max(m["h"], k["h"]) / 2 for k in kept):
            continue
        kept.append(m)
        if len(kept) >= limit:
            break
    return kept
