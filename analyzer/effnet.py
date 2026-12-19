"""Discogs-EffNet embeddings and style predictions without Essentia.

Essentia has no Windows wheels, so this reproduces its TensorflowInputMusiCNN front-end in numpy
and runs MTG's published ONNX model (discogs-effnet-bsdynamic-1.onnx) under onnxruntime.

Front-end (Essentia TensorflowInputMusiCNN / TensorflowPredictEffnetDiscogs):
  16 kHz mono; frames of 512 with hop 256, Hann window; magnitude spectrum, squared (power);
  96 mel bands 0-8000 Hz, Slaney mel scale, unit-area triangles; log10(1 + 10000 * x);
  patches of 128 frames with hop 62 -> model input [batch, 128, 96].
"""

from __future__ import annotations

import json
import os
import subprocess
from functools import lru_cache
from pathlib import Path

# onnxruntime makes outbound telemetry connections unless this is set before it is imported
# (also inherited by worker processes). The analyzer shouldn't phone home.
os.environ.setdefault("ORT_DISABLE_TELEMETRY", "1")

import numpy as np

SR = 16000
FRAME = 512
HOP = 256
BANDS = 96
PATCH = 128
PATCH_HOP = 62

# MODELS_DIR: where the model files are kept (the container keeps them in its data volume, /data/models).
MODELS = Path(os.environ.get("MODELS_DIR") or Path(__file__).parent / "models")
MODEL_URL = "https://essentia.upf.edu/models/feature-extractors/discogs-effnet/"
MODEL_FILES = ["discogs-effnet-bsdynamic-1.onnx", "discogs-effnet-bs64-1.json"]
MODEL_LICENSE = (
    "The analyzer uses Discogs-EffNet by the Music Technology Group, Universitat Pompeu Fabra (Essentia models, "
    "https://essentia.upf.edu/models.html), licensed CC BY-NC-SA 4.0 "
    "(https://creativecommons.org/licenses/by-nc-sa/4.0/): free for non-commercial use. "
    "For commercial use, MTG offers a proprietary license.")


def ensure_models() -> None:
    """Fetch MTG's model files on first use (they aren't part of the code or the image), and say whose they are."""
    import urllib.request

    missing = [n for n in MODEL_FILES if not (MODELS / n).exists()]
    if not missing:
        return
    print(MODEL_LICENSE, flush=True)
    MODELS.mkdir(parents=True, exist_ok=True)
    for name in missing:
        dest = MODELS / name
        print(f"downloading {MODEL_URL + name}", flush=True)
        tmp = dest.with_suffix(dest.suffix + ".part")
        urllib.request.urlretrieve(MODEL_URL + name, tmp)
        tmp.replace(dest)


def decode(path: str | Path, sr: int = SR) -> np.ndarray:
    """Decode any audio file to mono float32 at `sr` with ffmpeg, downmixed as Essentia does."""
    out = subprocess.run(
        ["ffmpeg", "-v", "error", "-nostdin", "-i", str(path), "-map", "0:a:0",
         "-ac", "2", "-ar", str(sr), "-f", "f32le", "-"],
        check=True, capture_output=True,
    ).stdout
    # (L+R)/2 like Essentia's MonoLoader; ffmpeg's "-ac 1" is 3 dB hotter and skews the embeddings.
    return np.frombuffer(out, dtype=np.float32).reshape(-1, 2).mean(axis=1).astype(np.float32)


def _hz_to_mel_slaney(f: np.ndarray) -> np.ndarray:
    f = np.asarray(f, dtype=np.float64)
    f_sp = 200.0 / 3
    mel = f / f_sp
    min_log_hz = 1000.0
    min_log_mel = min_log_hz / f_sp
    logstep = np.log(6.4) / 27.0
    return np.where(f >= min_log_hz, min_log_mel + np.log(np.maximum(f, 1e-10) / min_log_hz) / logstep, mel)


def _mel_to_hz_slaney(m: np.ndarray) -> np.ndarray:
    m = np.asarray(m, dtype=np.float64)
    f_sp = 200.0 / 3
    f = f_sp * m
    min_log_hz = 1000.0
    min_log_mel = min_log_hz / f_sp
    logstep = np.log(6.4) / 27.0
    return np.where(m >= min_log_mel, min_log_hz * np.exp(logstep * (m - min_log_mel)), f)


@lru_cache(maxsize=1)
def mel_filters() -> np.ndarray:
    """[BANDS, FRAME//2+1] Slaney-scale triangles, each normalized to unit area."""
    fft_freqs = np.linspace(0, SR / 2, FRAME // 2 + 1)
    mel_pts = np.linspace(_hz_to_mel_slaney(0.0), _hz_to_mel_slaney(SR / 2), BANDS + 2)
    hz_pts = _mel_to_hz_slaney(mel_pts)
    fb = np.zeros((BANDS, len(fft_freqs)))
    for i in range(BANDS):
        lo, mid, hi = hz_pts[i], hz_pts[i + 1], hz_pts[i + 2]
        up = (fft_freqs - lo) / (mid - lo)
        down = (hi - fft_freqs) / (hi - mid)
        fb[i] = np.maximum(0, np.minimum(up, down)) * (2.0 / (hi - lo))
    return fb.astype(np.float32)


@lru_cache(maxsize=1)
def _window() -> np.ndarray:
    # Essentia's "hann" (normalized=false) is the symmetric Hann window.
    return np.hanning(FRAME).astype(np.float32)


MEL_CHUNK = 4096  # frames per FFT block (~16 MB of frames, ~17 MB of spectrum)


def melspectrogram(x: np.ndarray) -> np.ndarray:
    """[frames, BANDS] log-compressed mel spectrogram.

    Computed a block of frames at a time, so memory stays flat with track length: done in one go, a
    27-minute track needed ~1.3 GB just for the frame indices, the frames and the complex128 FFT, and
    the analyzer's 2 GB CT ran out (2026-11-08)."""
    # Essentia's FrameCutter (startFromZero=false) centres the first frame on sample 0.
    pad = FRAME // 2
    x = np.concatenate([np.zeros(pad, np.float32), x, np.zeros(pad, np.float32)])
    n = 1 + max(0, (len(x) - FRAME) // HOP)
    if len(x) < FRAME:
        x = np.pad(x, (0, FRAME - len(x)))
    view = np.lib.stride_tricks.sliding_window_view(x, FRAME)[::HOP][:n]  # no copy
    out = np.empty((n, BANDS), np.float32)
    fb, win = mel_filters().T, _window()
    for i in range(0, n, MEL_CHUNK):
        frames = view[i:i + MEL_CHUNK] * win
        power = np.abs(np.fft.rfft(frames, axis=1)).astype(np.float32) ** 2
        out[i:i + MEL_CHUNK] = np.log10(1.0 + 10000.0 * (power @ fb))
    return out


def patches(mel: np.ndarray) -> np.ndarray:
    """[n, PATCH, BANDS]; a track shorter than one patch is zero-padded to one."""
    if len(mel) < PATCH:
        mel = np.pad(mel, ((0, PATCH - len(mel)), (0, 0)))
    starts = range(0, len(mel) - PATCH + 1, PATCH_HOP)
    return np.stack([mel[s:s + PATCH] for s in starts])


class EffNet:
    def __init__(self, providers: list[str] | None = None, threads: int = 0):
        import onnxruntime as ort

        ensure_models()
        # onnxruntime ships with Microsoft telemetry enabled; the analyzer shouldn't phone home
        if hasattr(ort, "disable_telemetry_events"):
            ort.disable_telemetry_events()
        providers = providers or ["CPUExecutionProvider"]
        if "CUDAExecutionProvider" in providers:
            try:  # bring in the CUDA/cuDNN DLLs from the nvidia-* wheels, when installed
                ort.preload_dlls()
            except Exception:
                pass
        opts = ort.SessionOptions()
        opts.intra_op_num_threads = threads  # 0 = onnxruntime's default
        opts.log_severity_level = 3
        self.session = ort.InferenceSession(
            str(MODELS / "discogs-effnet-bsdynamic-1.onnx"), sess_options=opts, providers=providers,
        )
        self.input = self.session.get_inputs()[0].name
        outs = self.session.get_outputs()
        self.outputs = [o.name for o in outs]
        meta = json.loads((MODELS / "discogs-effnet-bs64-1.json").read_text(encoding="utf-8"))
        self.classes: list[str] = meta["classes"]

    def run(self, p: np.ndarray, batch: int = 64) -> tuple[np.ndarray, np.ndarray]:
        """Returns (embeddings [n, 1280], predictions [n, 400])."""
        embs, preds = [], []
        for i in range(0, len(p), batch):
            res = self.session.run(self.outputs, {self.input: p[i:i + batch]})
            # Tell the outputs apart by width rather than trusting their names.
            emb = next(r for r in res if r.shape[-1] == 1280)
            pred = next(r for r in res if r.shape[-1] == 400)
            embs.append(emb)
            preds.append(pred)
        return np.concatenate(embs), np.concatenate(preds)

    def analyze(self, path: str | Path) -> dict:
        x = decode(path)
        e, p = self.run(patches(melspectrogram(x)))
        return {
            "duration": len(x) / SR,
            "embedding": e.mean(axis=0),
            "styles": p.mean(axis=0),
            "patches": len(e),
        }

    def top_styles(self, styles: np.ndarray, k: int = 5) -> list[tuple[str, float]]:
        idx = np.argsort(styles)[::-1][:k]
        return [(self.classes[i], float(styles[i])) for i in idx]
