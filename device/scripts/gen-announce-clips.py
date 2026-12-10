#!/usr/bin/env python3
"""Generate pre-recorded offline English spoken-IP WAV clips for openDot.

Uses CMU Flite's Arctic US English voice (libflite_cmu_us_slt) + ffmpeg to
produce 24 kHz, 16-bit mono S16_LE PCM WAV clips in device/internal/announce/clips/.
Each clip is high-passed at 120 Hz (matching the Echo Dot 2 speaker passband),
tightly trimmed to <= 15 ms leading/trailing silence, peak-normalised for
uniform loudness across clips, and shaped with an 8 ms raised-cosine edge fade
so stitched sequences never click.
"""

from __future__ import annotations

import array
import ctypes
import math
import pathlib
import subprocess
import tempfile
import wave

TARGET_RATE = 24000
SILENCE_THRESHOLD = 280  # ~ -41 dBFS in int16
PAD_MS = 14.0
FADE_MS = 8.0
PEAK_TARGET = int(0.84 * 32767)  # ~ -1.5 dBFS per-clip normalised peak

CLIPS: dict[str, str] = {
    "zero": "zero",
    "one": "one",
    "two": "two",
    "three": "three",
    "four": "four",
    "five": "five",
    "six": "six",
    "seven": "seven",
    "eight": "eight",
    "nine": "nine",
    "dot": "dot",
    "intro": "I'm online. My address is",
}


class CstWave(ctypes.Structure):
    _fields_ = [
        ("type", ctypes.c_char_p),
        ("sample_rate", ctypes.c_int),
        ("num_samples", ctypes.c_int),
        ("num_channels", ctypes.c_int),
        ("samples", ctypes.POINTER(ctypes.c_int16)),
    ]


def load_flite():
    flite = ctypes.CDLL("libflite.so.1")
    ctypes.CDLL("libflite_usenglish.so.1", ctypes.RTLD_GLOBAL)
    ctypes.CDLL("libflite_cmulex.so.1", ctypes.RTLD_GLOBAL)
    slt = ctypes.CDLL("libflite_cmu_us_slt.so.1")
    flite.flite_init()
    slt.register_cmu_us_slt.restype = ctypes.c_void_p
    voice = slt.register_cmu_us_slt(None)
    flite.flite_text_to_wave.argtypes = [ctypes.c_char_p, ctypes.c_void_p]
    flite.flite_text_to_wave.restype = ctypes.POINTER(CstWave)
    flite.delete_wave.argtypes = [ctypes.POINTER(CstWave)]
    flite.delete_wave.restype = None
    return flite, voice


def synth_24k_filtered(flite, voice, text: str) -> array.array:
    w_ptr = flite.flite_text_to_wave(text.encode("utf-8"), voice)
    try:
        sr = w_ptr.contents.sample_rate
        n = w_ptr.contents.num_samples
        raw = array.array("h", (w_ptr.contents.samples[i] for i in range(n)))
    finally:
        flite.delete_wave(w_ptr)

    with tempfile.TemporaryDirectory() as tmp:
        in_wav = pathlib.Path(tmp) / "in.wav"
        out_wav = pathlib.Path(tmp) / "out.wav"
        with wave.open(str(in_wav), "wb") as wf:
            wf.setnchannels(1)
            wf.setsampwidth(2)
            wf.setframerate(sr)
            wf.writeframes(raw.tobytes())

        subprocess.run(
            [
                "ffmpeg",
                "-nostdin",
                "-y",
                "-loglevel",
                "error",
                "-i",
                str(in_wav),
                "-af",
                "highpass=f=120,lowpass=f=7500",
                "-ar",
                str(TARGET_RATE),
                "-ac",
                "1",
                "-c:a",
                "pcm_s16le",
                str(out_wav),
            ],
            check=True,
        )

        with wave.open(str(out_wav), "rb") as rf:
            assert rf.getnchannels() == 1
            assert rf.getsampwidth() == 2
            assert rf.getframerate() == TARGET_RATE
            frames = rf.readframes(rf.getnframes())
    samples = array.array("h")
    samples.frombytes(frames)
    return samples


def trim_normalise_fade(samples: array.array) -> array.array:
    active = [i for i, s in enumerate(samples) if abs(s) > SILENCE_THRESHOLD]
    if not active:
        raise ValueError("synthesised clip contains no audible speech")

    pad = int(TARGET_RATE * PAD_MS / 1000.0)
    start = max(0, active[0] - pad)
    end = min(len(samples), active[-1] + pad + 1)
    trimmed = samples[start:end]

    peak = max(abs(s) for s in trimmed)
    scale = PEAK_TARGET / float(peak)

    fade_n = min(int(TARGET_RATE * FADE_MS / 1000.0), len(trimmed) // 4)
    out = array.array("h", [0] * len(trimmed))
    n = len(trimmed)
    for i, s in enumerate(trimmed):
        env = 1.0
        if fade_n > 0 and i < fade_n:
            env = 0.5 * (1.0 - math.cos(math.pi * i / fade_n))
        elif fade_n > 0 and i >= n - fade_n:
            k = n - 1 - i
            env = 0.5 * (1.0 - math.cos(math.pi * k / fade_n))
        v = int(round(s * scale * env))
        out[i] = max(-32768, min(32767, v))
    return out


def main() -> None:
    repo_root = pathlib.Path(__file__).resolve().parents[2]
    out_dir = repo_root / "device" / "internal" / "announce" / "clips"
    out_dir.mkdir(parents=True, exist_ok=True)

    flite, voice = load_flite()
    total_bytes = 0
    for name, phrase in CLIPS.items():
        raw_24k = synth_24k_filtered(flite, voice, phrase)
        shaped = trim_normalise_fade(raw_24k)
        wav_path = out_dir / f"{name}.wav"
        with wave.open(str(wav_path), "wb") as wf:
            wf.setnchannels(1)
            wf.setsampwidth(2)
            wf.setframerate(TARGET_RATE)
            wf.writeframes(shaped.tobytes())
        sz = wav_path.stat().st_size
        total_bytes += sz
        dur_ms = len(shaped) * 1000.0 / TARGET_RATE
        print(f"{name:6s}: {dur_ms:6.1f} ms  ({sz:6d} bytes)  phrase={phrase!r}")

    limit = 512 * 1024
    print(f"TOTAL: {total_bytes} bytes ({total_bytes / 1024:.1f} KiB) / {limit} bytes limit")
    if total_bytes > limit:
        raise SystemExit(f"clip budget exceeded: {total_bytes} > {limit}")


if __name__ == "__main__":
    main()
