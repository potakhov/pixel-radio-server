"""Phase-1 station prototype: seeds -> a simulated station run, printed for judging by ear.

    uv run python station.py --seeds "Crematory" "Insomnium" ... [--n 40] [--adventure 0.5]
                             [--seed-share 0.35] [--neighbours 25] [--rng 1]
                             [--up "Artist - Title" ...] [--down "Artist - Title" ...]
                             [--played "Artist - Title" ...]

This is where the recommender is tuned; the Go server ports whatever survives.
Not here yet: the external artist graph (graph.py), CLAP steering, vote fading (it needs a play
clock; judge it with the Go replay: `replay -sweep` covers vote_half_life and vote_floor).
"""

from __future__ import annotations

import argparse
import os
import re
import sqlite3
import warnings
from collections import defaultdict
from dataclasses import dataclass
from pathlib import Path

import numpy as np

HERE = Path(__file__).parent
INTRO_RE = re.compile(r"\b(intro|outro|interlude|prelude|intermezzo|prologue|epilogue)\b", re.I)
VERSION_RE = re.compile(r"\s*[\(\[][^)\]]*[\)\]]\s*")  # "(Live)", "[Remastered 2009]", "(Bonus Track)"
LIVE_RE = re.compile(r"[\(\[][^)\]]*\blive\b|\blive (at|in|from)\b|\blive tracks\b|\bunplugged\b", re.I)
COMPILATION_RE = re.compile(r"compilation|best of|greatest|collection|anthology|split|\(\d{4}\s*-\s*\d{4}\)", re.I)


@dataclass
class Library:
    rows: list[dict]
    emb: np.ndarray        # [n, 1280], mean-centred and L2-normalised
    styles: np.ndarray     # [n, 400]
    classes: list[str]
    artist_of: np.ndarray  # [n] artist index
    artists: list[str]
    centroids: np.ndarray  # [n_artists, 1280], normalised
    playable: np.ndarray   # [n] bool: passes the hard filters (intro, kind, one per recording group)
    group: np.ndarray      # [n] recording group id
    song: np.ndarray       # [n] song id: same artist + normalised title, across releases


def _norm(x: np.ndarray) -> np.ndarray:
    return x / np.maximum(np.linalg.norm(x, axis=-1, keepdims=True), 1e-9)


def load(db_path: str, allow_live: bool = False) -> Library:
    import json

    db = sqlite3.connect(db_path)
    db.row_factory = sqlite3.Row
    rows = [dict(r) for r in db.execute(
        "SELECT * FROM tracks WHERE error IS NULL AND embedding IS NOT NULL ORDER BY path")]
    raw = np.stack([np.frombuffer(r.pop("embedding"), np.float16) for r in rows]).astype(np.float32)
    styles = np.stack([np.frombuffer(r.pop("styles"), np.float16) for r in rows]).astype(np.float32)
    # The library is homogeneous (mostly metal), so raw cosines all sit near 1. Removing the
    # library mean makes them spread out and discriminate within it.
    emb = _norm(raw - raw.mean(axis=0))
    classes = json.loads((HERE / "models" / "discogs-effnet-bs64-1.json").read_text(encoding="utf-8"))["classes"]

    artists = sorted({r["artist"] for r in rows})
    a_idx = {a: i for i, a in enumerate(artists)}
    artist_of = np.array([a_idx[r["artist"]] for r in rows])
    centroids = _norm(np.stack([emb[artist_of == i].mean(axis=0) for i in range(len(artists))]))

    group = _recording_groups(rows, emb, artist_of)
    playable = np.ones(len(rows), bool)
    for i, r in enumerate(rows):
        kind = (r["kind"] or "Album")
        if (r["duration"] or 0) < 90 or INTRO_RE.search(r["title"] or ""):
            playable[i] = False
        elif kind == "Demo" or (not allow_live and (kind == "Live" or LIVE_RE.search(
                f"{r['title']} | {r['album_path']}"))):
            playable[i] = False
    # One representative per recording group: prefer studio albums over compilations/editions, then earliest year.
    best: dict[int, int] = {}
    for i in np.flatnonzero(playable):
        g = group[i]
        if g not in best or _rank(rows[i]) < _rank(rows[best[g]]):
            best[g] = i
    keep = np.zeros(len(rows), bool)
    keep[list(best.values())] = True
    playable &= keep
    song_ids: dict[tuple, int] = {}
    song = np.array([song_ids.setdefault((artist_of[i], _title_key(r["title"])), len(song_ids))
                     for i, r in enumerate(rows)])
    return Library(rows, emb, styles, classes, artist_of, artists, centroids, playable, group, song)


def _rank(r: dict) -> tuple:
    comp = bool(COMPILATION_RE.search(r["album_path"] or ""))
    edition = bool(re.search(r"edition|reissue|remaster|deluxe|bonus", r["album_path"] or "", re.I))
    year = int(r["year"]) if (r["year"] or "").isdigit() else 9999
    return (r["kind"] != "Album", comp, edition, year)


def _title_key(t: str) -> str:
    t = VERSION_RE.sub(" ", t or "").casefold()
    return re.sub(r"[^\w]+", " ", t).strip()


def _recording_groups(rows, emb, artist_of) -> np.ndarray:
    """Same artist + same normalised title + (duration within 4 s or near-identical audio)."""
    group = np.arange(len(rows))
    buckets = defaultdict(list)
    for i, r in enumerate(rows):
        buckets[(artist_of[i], _title_key(r["title"]))].append(i)
    for members in buckets.values():
        for j, i in enumerate(members):
            for k in members[:j]:
                same_len = abs((rows[i]["duration"] or 0) - (rows[k]["duration"] or 0)) <= 4
                if same_len or float(emb[i] @ emb[k]) > 0.97:
                    group[i] = group[k]
                    break
    return group


# ---------------------------------------------------------------- station

# Votes act at three ranges (Go: radio.Params): the song itself heavily, its artist lightly
# (an adjustment of ARTIST_LEAN·tanh(net/2)), and near neighbours by sound through a kernel that counts 0
# below its floor. Keep in step with radio.DefaultParams.
W_SONG_UP, W_SONG_DOWN, ARTIST_LEAN = 0.06, 0.5, 0.35
W_UP, UP_FLOOR, W_DOWN, DOWN_FLOOR = 0.5, 0.0, 0.4, 0.75
W_ADJ, SEED_ADJ = 0.08, 2.0
# A full play is a weak 👍 in the sound term only (not the song term or the artist lean). Go also fades votes by
# plays on the station (VOTE_HALF_LIFE plays, down to VOTE_FLOOR; full plays fade out completely).
W_PLAYED, VOTE_HALF_LIFE, VOTE_FLOOR = 0.25, 400, 0.25
# A liked track's own vote in its own sound term (any release of the song): 0 leaves it out, so a liked song
# doesn't also match itself perfectly (Go: UpSelf, 2026-11-09). Go's song fatigue (a song's odds ×0.3 per pick in
# the last 21 days) has no counterpart here: this prototype never repeats a song at all.
UP_SELF = 0.0


def _kernel(c: np.ndarray, floor: float) -> np.ndarray:
    return c if floor <= 0 else np.clip((c - floor) / (1 - floor), 0, None)


class Station:
    def __init__(self, lib: Library, seeds: list[str], adventure: float = 0.5, seed_share: float = 0.35,
                 rng: int = 1):
        self.lib = lib
        names = {a.casefold(): i for i, a in enumerate(lib.artists)}
        missing = [s for s in seeds if s.casefold() not in names]
        if missing:
            raise SystemExit(f"not in the analyzed library: {missing}")
        self.seed_artists = [names[s.casefold()] for s in seeds]
        self.is_seed = np.isin(lib.artist_of, self.seed_artists)
        self.adventure = adventure
        self.seed_share = seed_share
        self.rng = np.random.default_rng(rng)
        self.up: list[int] = []
        self.down: list[int] = []
        self.played: list[int] = []  # full plays without a vote
        self.history: list[int] = []

    # similarity of every track to the seeds: per seed artist, the mean of the top-10 cosines to that
    # artist's tracks, then the max over seed artists (keeps a multi-artist station multi-modal
    # instead of averaging six artists into one blurry centroid).
    def seed_sim(self) -> np.ndarray:
        lib = self.lib
        per_seed = []
        for a in self.seed_artists:
            S = lib.emb[(lib.artist_of == a) & lib.playable]
            sims = lib.emb @ S.T
            k = min(10, sims.shape[1])
            per_seed.append(np.sort(sims, axis=1)[:, -k:].mean(axis=1))
        return np.max(per_seed, axis=0)

    def artist_sim(self) -> np.ndarray:
        lib = self.lib
        return (lib.centroids @ lib.centroids[self.seed_artists].T).max(axis=1)[lib.artist_of]

    def style_sim(self) -> np.ndarray:
        """Cosine between each track's Discogs style vector and the seeds' style profile. sqrt damps
        the dominant styles so the profile isn't just "Death Metal"; this is what keeps ambient
        interludes, soundtrack pieces and dungeon-synth intros out of a melodic death station."""
        lib = self.lib
        if not hasattr(self, "_style"):
            S = np.sqrt(lib.styles)
            prof = _norm(S[self.is_seed & lib.playable].mean(axis=0))
            self._style = _norm(S) @ prof
        return self._style

    def scores(self) -> tuple[np.ndarray, dict]:
        lib = self.lib
        parts = {"seed": self.seed_sim(), "artist": self.artist_sim(), "style": self.style_sim()}
        total = 0.55 * parts["seed"] + 0.2 * parts["artist"] + 0.25 * parts["style"]
        played = [i for i in self.played if i not in self.up and i not in self.down]
        if self.up or played:
            ups = self.up + played
            w = np.array([1.0] * len(self.up) + [W_PLAYED] * len(played))
            sims = _kernel(lib.emb @ lib.emb[ups].T, UP_FLOOR) * w
            if UP_SELF != 1:
                own = lib.song[:, None] == lib.song[ups][None, :]
                sims = np.where(own, sims * UP_SELF if UP_SELF else -np.inf, sims)
            top = np.sort(sims, axis=1)[:, -3:]
            top = np.where(np.isfinite(top), top, np.nan)
            with np.errstate(invalid="ignore"), warnings.catch_warnings():
                warnings.simplefilter("ignore", RuntimeWarning)  # a row with only its own song: 0
                pos = np.nan_to_num(np.nanmean(top, axis=1))
            parts["up"] = pos
            total = total + W_UP * pos
        if self.down:
            neg = np.clip(_kernel(lib.emb @ lib.emb[self.down].T, DOWN_FLOOR), 0, None).max(axis=1)
            parts["down"] = neg
            total = total - W_DOWN * neg
        song = np.zeros(len(lib.rows))
        for i in self.up:
            song[lib.song == lib.song[i]] = W_SONG_UP
        for i in self.down:
            song[lib.song == lib.song[i]] = -W_SONG_DOWN
        if self.up or self.down:
            parts["song"] = song
            total = total + song + W_ADJ * self.lean()[lib.artist_of]
        return total, parts

    def lean(self) -> np.ndarray:
        """Per artist: the adjustment from net votes (+1 per like, -1 per dislike)."""
        net = np.zeros(len(self.lib.artists))
        for i in self.up:
            net[self.lib.artist_of[i]] += 1
        for i in self.down:
            net[self.lib.artist_of[i]] -= 1
        return ARTIST_LEAN * np.tanh(net / 2)

    def allowed(self) -> np.ndarray:
        lib = self.lib
        ok = lib.playable.copy()
        if self.history:
            ok[self.history] = False
            for i in self.history[-4:]:            # artist gap of 4 tracks
                ok &= lib.artist_of != lib.artist_of[i]
            recent_albums = {lib.rows[i]["album_path"] for i in self.history[-12:]}
            ok &= np.array([r["album_path"] not in recent_albums for r in lib.rows])
            # song cooldown: the same song from another release (re-recording, live, remaster) counts too
            ok &= ~np.isin(lib.song, lib.song[self.history])
        return ok

    def _fatigue(self, a: int) -> float:
        """Halve an artist's chances for each play in the last 20 picks."""
        recent = [self.lib.artist_of[i] for i in self.history[-20:]]
        return 0.5 ** recent.count(a)

    def next(self) -> tuple[int, dict]:
        """Two-stage pick: artist first, then a track by that artist. Ranking tracks directly lets
        artists with big catalogues crowd the top of the list."""
        lib = self.lib
        total, parts = self.scores()
        ok = self.allowed()
        from_seed = self.rng.random() < self.seed_share

        # artist score = mean of its 3 best allowed tracks
        cand_artists = []
        for a in (self.seed_artists if from_seed else range(len(lib.artists))):
            if not from_seed and a in self.seed_artists:
                continue
            t = np.flatnonzero(ok & (lib.artist_of == a))
            if len(t):
                cand_artists.append((a, float(np.sort(total[t])[-3:].mean()), t))
        if not cand_artists:  # everything is on cooldown: relax to any allowed track
            from_seed = not from_seed
            return self.next()

        if from_seed:
            # seeds are equals: uniform, modulated by fatigue and the lean from votes
            lean = self.lean()
            w = np.array([self._fatigue(a) * 2 ** (SEED_ADJ * lean[a]) for a, _, _ in cand_artists])
        else:
            cand_artists.sort(key=lambda x: -x[1])
            # pool (Go: radio.explorePool): decided by similarity to the seeds (vote-free base score),
            # every artist within 0.08 + 0.18*adventure of the best, plus liked artists, at least 16.
            # Likes reorder the pool through the full score but don't shrink it.
            base = 0.55 * parts["seed"] + 0.2 * parts["artist"] + 0.25 * parts["style"]
            bscore = {a: float(np.sort(base[t])[-3:].mean()) for a, _, t in cand_artists}
            liked = {int(lib.artist_of[i]) for i in self.up}
            cut = max(bscore.values()) - (0.08 + 0.18 * self.adventure)
            pool = [x for x in cand_artists if bscore[x[0]] >= cut or x[0] in liked]
            cand_artists = pool if len(pool) >= 16 else cand_artists[:16]
            sc = np.array([x[1] for x in cand_artists])
            tau = 0.02 + 0.10 * self.adventure
            w = np.exp((sc - sc.max()) / tau) * np.array([self._fatigue(a) for a, _, _ in cand_artists])
        k = int(self.rng.choice(len(cand_artists), p=w / w.sum()))
        a, a_score, tracks = cand_artists[k]

        z = (total[tracks] - total[tracks].max()) / 0.03
        p = np.exp(z) / np.exp(z).sum()
        pick = int(self.rng.choice(tracks, p=p))
        self.history.append(pick)
        why = {k2: float(v[pick]) for k2, v in parts.items()}
        why.update(total=float(total[pick]), rank=int(np.flatnonzero(np.argsort(-total[tracks]) == np.flatnonzero(tracks == pick)[0])[0]) + 1,
                   bucket="seed" if from_seed else "explore", artist_rank=k + 1, artist_score=a_score)
        return pick, why


def find_track(lib: Library, spec: str) -> int:
    artist, _, title = spec.partition(" - ")
    for i, r in enumerate(lib.rows):
        if r["artist"].casefold() == artist.strip().casefold() and _title_key(r["title"]) == _title_key(title):
            return i
    raise SystemExit(f"track not found: {spec}")


def style_line(lib: Library, i: int, k: int = 3) -> str:
    s = lib.styles[i]
    idx = np.argsort(s)[::-1][:k]
    return ", ".join(f"{lib.classes[j].split('---')[-1]}" for j in idx)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--db", default=os.path.join(os.environ["DATA_DIR"], "features.sqlite") if os.environ.get("DATA_DIR") else str(HERE / "cache" / "features.sqlite"))
    ap.add_argument("--seeds", nargs="+", required=True)
    ap.add_argument("--n", type=int, default=40)
    ap.add_argument("--adventure", type=float, default=0.5)
    ap.add_argument("--seed-share", type=float, default=0.35)
    ap.add_argument("--neighbours", type=int, default=25, help="print the N closest non-seed artists")
    ap.add_argument("--live", action="store_true")
    ap.add_argument("--rng", type=int, default=1)
    ap.add_argument("--up", action="append", default=[])
    ap.add_argument("--down", action="append", default=[])
    ap.add_argument("--played", action="append", default=[], help="a full play without a vote (a weak 👍)")
    args = ap.parse_args()

    lib = load(args.db, allow_live=args.live)
    st = Station(lib, args.seeds, args.adventure, args.seed_share, args.rng)
    st.up = [find_track(lib, s) for s in args.up]
    st.down = [find_track(lib, s) for s in args.down]
    st.played = [find_track(lib, s) for s in args.played]

    print(f"library: {len(lib.rows)} analyzed tracks, {int(lib.playable.sum())} playable after filters/dedup, "
          f"{len(lib.artists)} artists\n")
    a_sim = (lib.centroids @ lib.centroids[st.seed_artists].T)
    order = np.argsort(a_sim.max(axis=1))[::-1]
    print(f"closest artists to the seeds (artist centroid cosine, max over seeds / nearest seed):")
    shown = 0
    for a in order:
        if a in st.seed_artists:
            continue
        near = st.seed_artists[int(np.argmax(a_sim[a]))]
        print(f"  {a_sim[a].max():.2f}  {lib.artists[a]:<28} ~ {lib.artists[near]}")
        shown += 1
        if shown >= args.neighbours:
            break

    print(f"\nstation run, {args.n} picks (adventure {args.adventure}, seed share {args.seed_share}):")
    for n in range(args.n):
        i, why = st.next()
        r = lib.rows[i]
        print(f"{n + 1:3}. [{why['bucket'][0]}] {r['artist']} - {r['title']}  ({r['year']} {r['album']})")
        print(f"       total {why['total']:.3f}  seed {why['seed']:.3f}  artist {why['artist']:.3f}  style {why['style']:.3f}"
              f"  artist#{why['artist_rank']} track#{why['rank']}"
              + (f"  up {why['up']:.2f}" if 'up' in why else "") + (f"  down {why['down']:.2f}" if 'down' in why else "")
              + f"   | {style_line(lib, i)}")


if __name__ == "__main__":
    main()
