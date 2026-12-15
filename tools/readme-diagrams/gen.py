#!/usr/bin/env python3
"""Generate the README and pipeline blueprint-style SVG diagrams.

Usage, from the repository root: python3 tools/readme-diagrams/gen.py docs/assets
"""
import sys
from xml.sax.saxutils import escape

FONT = "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace"
TEXT = "#e8f1ff"
BG = "#103f73"
NODE_FS, NODE_CW, NODE_LH = 13, 7.9, 17
LBL_FS, LBL_CW, LBL_LH = 11, 6.7, 14

CATS = {
    "start":   ("#7dd3fc", "#7dd3fc", 0.20, False),
    "check":   ("#5eead4", "#2dd4bf", 0.18, False),
    "draw":    ("#c4b5fd", "#a78bfa", 0.20, False),
    "publish": ("#fde68a", "#facc15", 0.16, False),
    "wrote":   ("#fdba74", "#fb923c", 0.20, False),
    "fail":    ("#f9a8d4", "#f472b6", 0.20, False),
    "stopped": ("#cbd5e1", "#94a3b8", 0.20, True),
}


class SVG:
    def __init__(self, w, h, title, desc):
        self.w, self.h = w, h
        self.title, self.desc = title, desc
        self.groups, self.edges, self.nodes, self.labels = [], [], [], []

    # --- primitives -------------------------------------------------------
    def node(self, cx, y, text, cat, w=None):
        lines = text.split("\n")
        if w is None:
            w = round(max(len(l) for l in lines) * NODE_CW + 26)
        h = len(lines) * NODE_LH + 16
        stroke, fill, op, dashed = CATS[cat]
        x = cx - w / 2
        dash = ' stroke-dasharray="5 3"' if dashed else ""
        out = [f'<rect x="{x:.1f}" y="{y}" width="{w}" height="{h}" rx="3" '
               f'fill="{fill}" fill-opacity="{op}" stroke="{stroke}" stroke-width="1.5"{dash}/>']
        ty = y + 8 + NODE_LH * 0.78
        for i, l in enumerate(lines):
            out.append(f'<text x="{cx}" y="{ty + i * NODE_LH:.1f}" text-anchor="middle" '
                       f'font-size="{NODE_FS}">{escape(l)}</text>')
        self.nodes.append("\n".join(out))
        return dict(cx=cx, x=x, y=y, w=w, h=h, top=y, bottom=y + h, left=x, right=x + w, cy=y + h / 2)

    def group(self, x, y, w, h, title, anchor="start"):
        tx = {"start": x + 14, "middle": x + w / 2, "end": x + w - 14}[anchor]
        self.groups.append(
            f'<rect x="{x}" y="{y}" width="{w}" height="{h}" fill="#ffffff" fill-opacity="0.03" '
            f'stroke="#b9d3f2" stroke-opacity="0.85" stroke-width="1.2" stroke-dasharray="6 4"/>\n'
            f'<line x1="{x}" y1="{y + 30}" x2="{x + w}" y2="{y + 30}" stroke="#b9d3f2" '
            f'stroke-opacity="0.85" stroke-width="1.2" stroke-dasharray="6 4"/>\n'
            f'<text x="{tx}" y="{y + 20}" text-anchor="{anchor}" font-size="13" '
            f'font-weight="600">{escape(title)}</text>')

    def edge(self, d, label=None, at=None, dashed=False):
        dash = ' stroke-dasharray="5 4"' if dashed else ""
        self.edges.append(f'<path d="{d}" fill="none" stroke="{TEXT}" stroke-opacity="0.9" '
                          f'stroke-width="1.3"{dash} marker-end="url(#arrow)"/>')
        if label:
            self.label(at[0], at[1], label)

    def label(self, cx, cy, text):
        lines = text.split("\n")
        w = round(max(len(l) for l in lines) * LBL_CW + 12)
        h = len(lines) * LBL_LH + 6
        x, y = cx - w / 2, cy - h / 2
        out = [f'<rect x="{x:.1f}" y="{y:.1f}" width="{w}" height="{h}" rx="2" fill="#0c2f57" '
               f'stroke="#b9d3f2" stroke-opacity="0.75" stroke-width="0.8"/>']
        for i, l in enumerate(lines):
            out.append(f'<text x="{cx}" y="{y + 3 + LBL_LH * 0.8 + i * LBL_LH:.1f}" '
                       f'text-anchor="middle" font-size="{LBL_FS}">{escape(l)}</text>')
        self.labels.append("\n".join(out))

    def start_dot(self, cx, cy):
        self.nodes.append(f'<circle cx="{cx}" cy="{cy}" r="6" fill="#7dd3fc"/>')

    def legend(self, x, y, w, items, compact=False):
        if compact:
            h = 44
            self.groups.append(
                f'<rect x="{x}" y="{y}" width="{w}" height="{h}" fill="none" stroke="#b9d3f2" '
                f'stroke-opacity="0.75" stroke-width="1" stroke-dasharray="6 4"/>')
            widths = [round(len(t) * NODE_CW + 24) for t, _ in items]
            total = sum(widths)
            gap = (w - 32 - total) / max(1, len(items) - 1)
            cx = x + 16
            for (t, cat), iw in zip(items, widths):
                stroke, fill, op, dashed = CATS[cat]
                dash = ' stroke-dasharray="5 3"' if dashed else ""
                ry = y + 9
                self.nodes.append(
                    f'<rect x="{cx:.1f}" y="{ry}" width="{iw}" height="26" rx="3" '
                    f'fill="{fill}" fill-opacity="{op}" stroke="{stroke}" stroke-width="1.3"{dash}/>\n'
                    f'<text x="{cx + iw / 2:.1f}" y="{ry + 17.5:.1f}" text-anchor="middle" '
                    f'font-size="12">{escape(t)}</text>')
                cx += iw + gap
            return
        h = 80
        self.groups.append(
            f'<rect x="{x}" y="{y}" width="{w}" height="{h}" fill="none" stroke="#b9d3f2" '
            f'stroke-opacity="0.85" stroke-width="1.2" stroke-dasharray="6 4"/>\n'
            f'<line x1="{x}" y1="{y + 28}" x2="{x + w}" y2="{y + 28}" stroke="#b9d3f2" '
            f'stroke-opacity="0.85" stroke-width="1.2" stroke-dasharray="6 4"/>\n'
            f'<text x="{x + w / 2}" y="{y + 19}" text-anchor="middle" font-size="12">Legend</text>')
        widths = [round(len(t) * NODE_CW + 26) for t, _ in items]
        gap = (w - 24 - sum(widths)) / (len(items) - 1)
        cx = x + 12
        for (t, cat), iw in zip(items, widths):
            self.node(cx + iw / 2, y + 40, t, cat, w=iw)
            cx += iw + gap

    # --- output -----------------------------------------------------------
    def render(self):
        w, h = self.w, self.h
        return f'''<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {w} {h}" width="{w}" height="{h}" role="img" aria-labelledby="t d">
<title id="t">{escape(self.title)}</title>
<desc id="d">{escape(self.desc)}</desc>
<defs>
<pattern id="minor" width="20" height="20" patternUnits="userSpaceOnUse"><path d="M 20 0 L 0 0 0 20" fill="none" stroke="#7fb0e6" stroke-opacity="0.13" stroke-width="0.6"/></pattern>
<pattern id="major" width="100" height="100" patternUnits="userSpaceOnUse"><rect width="100" height="100" fill="url(#minor)"/><path d="M 100 0 L 0 0 0 100" fill="none" stroke="#9cc3ee" stroke-opacity="0.26" stroke-width="1"/></pattern>
<marker id="arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 1 L 9 5 L 0 9 z" fill="{TEXT}"/></marker>
</defs>
<rect width="{w}" height="{h}" fill="{BG}"/>
<rect width="{w}" height="{h}" fill="url(#major)"/>
<g font-family="{FONT}" fill="{TEXT}">
<text x="{w / 2}" y="38" text-anchor="middle" font-size="22" font-weight="600">{escape(self.heading)}</text>
{chr(10).join(self.groups)}
{chr(10).join(self.edges)}
{chr(10).join(self.nodes)}
{chr(10).join(self.labels)}
</g>
</svg>
'''


def curve(x1, y1, x2, y2):
    """Vertical S-curve from (x1,y1) down/up to (x2,y2)."""
    my = (y1 + y2) / 2
    return f"M {x1} {y1} C {x1} {my} {x2} {my} {x2} {y2}"


def hcurve(x1, y1, x2, y2):
    """Horizontal S-curve from (x1,y1) left/right to (x2,y2)."""
    mx = (x1 + x2) / 2
    return f"M {x1} {y1} C {mx} {y1} {mx} {y2} {x2} {y2}"


# ---------------------------------------------------------------------------
# One track (embedded in docs/download-pipeline.md)
# ---------------------------------------------------------------------------
def track():
    s = SVG(1020, 1620,
            "How amdl downloads one track",
            "Statechart of one track: resolving metadata, standalone covers, and T=0ms cover prefetch; then for each codec in "
            "download.quality_priority, followed by aac-lc when codec_alternative is on, a fetch phase "
            "(choose the web enhancedHls manifest, the in-process amcore-hiro-go device manifest via subPlaybackDispatch for Hi-Res ALAC when "
            "alac_max_sample_rate is above 48 kHz or sets no ceiling, or webplayback for aac-lc; claim "
            "the output path; fetch the embedded cover and lyrics once per track; download encrypted "
            "segments via adaptive 4-stream Range requests with non-destructive tail hedging) and a "
            "decrypt phase (decrypt in-process with amcore-hiro-go/fairplay hardware AES, stream straight into the pure-Go "
            "progressive M4A muxer with head free reservation and inline packet verification for ALAC Rice / Atmos CRC-16 / AAC, "
            "pure-Go container layout verification when check_integrity is on, zero-copy faststart "
            "head-moov tag with 16 KiB free padding, move into downloads_dir). Each codec gets one fetch. "
            "Fetch retries are shared across codecs, with separate decrypt attempts per codec. End states: completed, skipped_existing, "
            "failed and cancelled.")
    s.heading = "one track, from link to file (pure Go)"
    s.legend(30, 56, 960, [("resolve", "start"), ("choose", "check"), ("fetch & decrypt", "draw"),
                           ("finish the file", "publish"), ("completed", "wrote"), ("failed", "fail"),
                           ("skipped / cancelled", "stopped")])
    MX = 560
    s.start_dot(MX, 168)
    A = s.node(MX, 196, "Resolving metadata,\ncover prefetch (T=0)", "start")
    s.edge(f"M {MX} 174 L {MX} {A['top'] - 1}")

    # regions
    s.group(36, 296, 790, 1170, "For each codec: quality_priority, then aac-lc")
    s.group(270, 356, 545, 474, "Fetch phase, retries shared across codecs")
    s.group(270, 898, 545, 550, "Decrypt & mux phase, max_attempts tries")

    B = s.node(MX, 406, "Choosing a manifest", "check")
    s.edge(curve(MX, A['bottom'], MX, B['top'] - 1), "metadata resolved", (MX, 274))

    C1 = s.node(402, 516, "web enhancedHls\nfrom amp-api", "check", w=150)
    C2 = s.node(MX, 516, "device manifest\nsubPlayback", "check", w=150)
    C3 = s.node(718, 516, "webplayback\nplay.* / direct", "check", w=150)
    s.edge(curve(MX - 40, B['bottom'], C1['cx'], C1['top'] - 1), "other codecs", (452, 474))
    s.edge(curve(MX, B['bottom'], C2['cx'], C2['top'] - 1), "Hi-Res ALAC,\ncap >48 kHz\nor no cap", (MX, 474))
    s.edge(curve(MX + 40, B['bottom'], C3['cx'], C3['top'] - 1), "aac-lc", (668, 474))

    D = s.node(MX, 626, "Claiming the output path", "check")
    for c, x in ((C1, MX - 50), (C2, MX), (C3, MX + 50)):
        s.edge(curve(c['cx'], c['bottom'], x, D['top'] - 1))

    E = s.node(MX, 726, "Adaptive Range download\n4-stream + tail hedging", "draw", w=230)
    s.edge(curve(MX, D['bottom'], MX, E['top'] - 1), "path is free:\ncover, lyrics once", (MX, 696))

    SK = s.node(930, 623, "skipped_existing", "stopped")
    s.edge(f"M {D['right']} {D['cy']} C 760 {D['cy']} 780 {SK['cy']} {SK['left'] - 1} {SK['cy']}",
           "file exists,\nno overwrite_existing", (742, D['cy'] + 2))

    F = s.node(MX, 948, "Decrypting in-process\namcore-hiro-go · hw AES", "draw", w=230)
    s.edge(curve(MX, E['bottom'], MX, F['top'] - 1), "encrypted checkpoint\nin temp_dir", (MX, 862))
    G = s.node(MX, 1052, "Pure-Go prog. M4A mux\nhead free + inline verify", "draw", w=230)
    s.edge(curve(MX, F['bottom'], MX, G['top'] - 1), "streaming samples\n(0 plaintext on disk)", (MX, 1020))
    H = s.node(MX, 1158, "Pure-Go container\nlayout verify", "publish", w=230)
    s.edge(curve(MX, G['bottom'], MX, H['top'] - 1), "check_integrity:\ntrue", (MX, 1126))
    I = s.node(MX, 1258, "Zero-copy faststart tag:\nhead moov + 16 KiB free", "publish", w=230)
    s.edge(curve(MX, H['bottom'], MX, I['top'] - 1), "ALAC / Atmos / AAC OK", (MX, 1228))
    s.edge(f"M {G['left']} {G['cy']} C 365 {G['cy']} 355 {G['cy'] + 30} 355 {G['cy'] + 80} "
           f"L 355 {I['cy'] - 40} C 355 {I['cy'] - 10} 375 {I['cy']} {I['left'] - 1} {I['cy']}",
           "check_integrity:\nfalse", (355, 1188))
    J = s.node(MX, 1364, "Atomic move into\ndownloads_dir", "publish", w=230)
    s.edge(curve(MX, I['bottom'], MX, J['top'] - 1), "faststart in temp_dir", (MX, 1334))

    DONE = s.node(MX, 1522, "completed", "wrote")
    s.edge(curve(MX, J['bottom'], MX, DONE['top'] - 1), "saved", (MX, 1492))

    # fallback, on the left
    K = s.node(150, 820, "Falling back to\nthe next codec", "check")
    s.edge(f"M 270 620 C 200 620 190 660 190 700 L 190 {K['top'] - 1}",
           "attempts run out,\nor codec not listed", (190, 740))
    s.edge(f"M 270 1160 C 210 1160 190 1120 190 1080 L 190 {K['bottom'] + 1}",
           "decrypt attempts\nrun out", (190, 1010))
    s.edge(f"M 110 {K['top']} L 110 466 C 110 436 130 424 160 424 L {B['left'] - 1} 424",
           "another codec\nis left", (175, 424))

    FAIL = s.node(110, 1522, "failed", "fail")
    s.edge(f"M 110 {K['bottom']} L 110 {FAIL['top'] - 1}", "no codec left", (110, 1290))
    s.edge(f"M {A['left']} {A['cy']} L 40 {A['cy']} C 22 {A['cy']} 18 {A['cy'] + 10} 18 {A['cy'] + 30} "
           f"L 18 {FAIL['cy'] - 30} C 18 {FAIL['cy'] - 8} 30 {FAIL['cy']} {FAIL['left'] - 1} {FAIL['cy']}",
           "metadata attempts\nrun out", (300, A['cy']))

    CAN = s.node(910, 1522, "cancelled", "stopped")
    s.edge(f"M 826 1400 C 900 1400 910 1440 910 {CAN['top'] - 1}", "job cancelled", (905, 1454))
    return s.render()


# ---------------------------------------------------------------------------
# Architecture (compact horizontal, embedded in README.md)
# ---------------------------------------------------------------------------
def architecture():
    s = SVG(1260, 610,
            "amdl pure-Go architecture",
            "Four client surfaces (Desktop App, Web Console, CLI and TUI, and MCP server with 4 progressive-disclosure tools covering 39 capabilities) "
            "share one pure-Go amdl engine over /api/v1 REST and SSE. Inside the single CGO_ENABLED=0 amdl binary (zero external wrapper, zero QEMU, zero FFmpeg), "
            "the HTTP API feeds the job queue backed by SQLite Schema v10, dispatches 7 built-in webhook presets or exec "
            "hooks, and runs each track through adaptive 4-stream Range downloads with tail hedging, "
            "in-process amcore-hiro-go Apple Music provisioning, FairPlay key acquisition, Hi-Res device manifests, and hardware AES-128-CBC decryption across all 6 desktop and server platforms (up to 10 accounts with in-app Apple ID and 2FA login), "
            "followed by a pure-Go streaming progressive M4A muxer with inline packet verification (ALAC Rice, Atmos CRC-16, AAC) and zero-copy faststart "
            "head-moov tagging with 16 KiB free padding. Direct HTTPS connects to Apple Auth and FairPlay endpoints alongside amp-api, play hosts, and Apple Media CDN.")
    s.heading = "amdl — one pure-Go engine, four surfaces"
    s.legend(24, 54, 1212, [
        ("client / hook", "start"),
        ("amdl pure-Go core", "check"),
        ("amcore-hiro-go (in-proc)", "draw"),
        ("on disk", "wrote"),
        ("Apple Music (direct HTTPS)", "publish"),
    ], compact=True)

    # --- Left column: 4 client surfaces + webhook targets -----------------
    s.group(24, 112, 224, 326, "4 client surfaces")
    s.node(136, 154, "Desktop App\nmacOS · Win · Linux", "start", w=196)
    s.node(136, 220, "Web Console\n/console/ · 419 KiB gz", "start", w=196)
    s.node(136, 286, "CLI & 20 Hz TUI\nJSON · interactive", "start", w=196)
    s.node(136, 352, "MCP (4 tools / 39 ops)\n& external scripts", "start", w=196)

    s.group(24, 456, 224, 134, "Automation targets")
    HOOK_T = s.node(136, 498, "7 Presets & Exec\nPlex · Jellyfin · Emby\nNavidrome · Telegram", "start", w=196)

    # --- Center column: single pure-Go amdl process -----------------------
    s.group(336, 112, 514, 478, "amdl — single pure-Go binary (0 wrapper, 0 FFmpeg)", anchor="middle")
    API = s.node(450, 158, "HTTP API & SSE\ninternal/api", "check", w=196)
    JOBS = s.node(732, 158, "Job Queue & Sync\ninternal/jobs", "check", w=196)
    DB = s.node(450, 290, "SQLite (Schema v10)\nrecords · runs · events", "wrote", w=196)
    PIPE = s.node(732, 266, "Fetch & FairPlay\namcore-hiro-go in-proc\n4-stream Range · hw AES", "draw", w=196)
    MUX = s.node(732, 392, "Pure-Go Prog. M4A\nALAC · Atmos · AAC\nfaststart · 0-copy tag", "check", w=196)
    HOOKS = s.node(450, 506, "Job Hooks\ninternal/hooks", "check", w=196)
    DD = s.node(732, 514, "downloads_dir\nfaststart .m4a · lyrics", "wrote", w=196)

    # Left <-> Center edges (gap x=248..336)
    s.edge(f"M 248 {API['cy']} L {API['left'] - 1} {API['cy']}", "/api/v1\nREST + SSE", (292, API['cy']))
    s.edge(f"M {HOOKS['left']} {HOOKS['cy']} L {HOOK_T['right'] + 1} {HOOKS['cy']}", "webhook\nor exec", (292, HOOKS['cy']))

    # Center internal edges (routed cleanly down the central spine x=591)
    s.edge(f"M {API['right']} {API['cy']} L {JOBS['left'] - 1} {JOBS['cy']}", "submit", (591, API['cy']))
    s.edge(f"M {JOBS['cx']} {JOBS['bottom']} L {PIPE['cx']} {PIPE['top'] - 1}", "per track", (JOBS['cx'], 236))
    s.edge(f"M {PIPE['cx']} {PIPE['bottom']} L {MUX['cx']} {MUX['top'] - 1}", "stream", (PIPE['cx'], 363))
    s.edge(f"M {MUX['cx']} {MUX['bottom']} L {DD['cx']} {DD['top'] - 1}", "atomic move", (MUX['cx'], 487))
    # JOBS -> DB and JOBS -> HOOKS via spine x=591
    s.edge(f"M {JOBS['left'] + 24} {JOBS['bottom']} C {JOBS['left'] + 24} 245 591 245 591 272 "
           f"L 591 {DB['cy'] - 12} C 591 {DB['cy']} 584 {DB['cy']} {DB['right'] + 1} {DB['cy']}",
           "persist", (591, 274))
    s.edge(f"M 591 {DB['cy']} L 591 {HOOKS['cy'] - 14} C 591 {HOOKS['cy']} 584 {HOOKS['cy']} {HOOKS['right'] + 1} {HOOKS['cy']}",
           "queued /\nended", (591, 444))

    # --- Right column: Apple Auth & FairPlay + Catalog & CDN --------------
    s.group(992, 112, 244, 224, "Apple Auth & FairPlay")
    s.node(1114, 156, "Apple ID · 2FA · Auth\nprovisioning · tokens\nup to 10 accounts", "publish", w=216)
    s.node(1114, 260, "FairPlay & Playback\nsubPlayback · /music/fps", "publish", w=216)

    s.group(992, 356, 244, 234, "Apple Catalog & CDN")
    AMP = s.node(1114, 400, "amp-api & play.*\ncatalog · lyrics · AAC-LC", "publish", w=216)
    CDN = s.node(1114, 496, "Apple Media CDN\nencrypted HLS segments", "publish", w=216)

    # Right -> Center edges (gap x=850..992 is 142px wide, centered at x=921)
    s.edge(hcurve(992, 224, PIPE['right'] + 1, PIPE['cy'] - 14),
           "FairPlay keys\nHi-Res m3u8", (921, 224))
    s.edge(hcurve(992, AMP['cy'], PIPE['right'] + 1, PIPE['cy'] + 6),
           "catalog, lyrics\nwebplayback", (921, 368))
    s.edge(hcurve(992, CDN['cy'], PIPE['right'] + 1, PIPE['cy'] + 22),
           "encrypted\nHLS media", (921, 466))
    return s.render()


if __name__ == "__main__":
    out = sys.argv[1]
    with open(f"{out}/architecture.svg", "w") as f:
        f.write(architecture())
    with open(f"{out}/track-download.svg", "w") as f:
        f.write(track())
