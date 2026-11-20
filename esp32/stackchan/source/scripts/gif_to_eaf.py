#!/usr/bin/env python3
"""
Convert GIF previews into ESP Emote Animation Format (.eaf) resources.

The generated files intentionally match the bundled emoji_large assets:

* 8-bit palette frames
* 125x160 default canvas
* 32px block height
* RLE-compressed blocks

This is meant for firmware resource iteration, not as a general-purpose EAF
authoring tool.
"""

from __future__ import annotations

import argparse
import collections
import shutil
import struct
import subprocess
import tempfile
from dataclasses import dataclass
from pathlib import Path
from typing import Sequence


DEFAULT_WIDTH = 125
DEFAULT_HEIGHT = 160
DEFAULT_BLOCK_HEIGHT = 32
DEFAULT_FPS = 20
DEFAULT_POSTERIZE_BITS = 3
MAX_COLORS = 256
EAF_FILE_MAGIC = b"\x89EAF"
EAF_FRAME_MAGIC = b"\x5a\x5a"
EAF_FRAME_PREFIX = b"_S" + (b"\x00" * 6) + b"\x01"
EAF_BIT_DEPTH_8 = 8
EAF_ENCODING_RLE = 0


@dataclass(frozen=True)
class RgbFrame:
    width: int
    height: int
    pixels: bytes


def parse_ppm(path: Path) -> RgbFrame:
    data = path.read_bytes()
    pos = 0

    def read_token() -> bytes:
        nonlocal pos
        while pos < len(data) and data[pos] in b" \t\r\n":
            pos += 1
        if pos < len(data) and data[pos] == ord("#"):
            while pos < len(data) and data[pos] not in b"\r\n":
                pos += 1
            return read_token()
        start = pos
        while pos < len(data) and data[pos] not in b" \t\r\n":
            pos += 1
        return data[start:pos]

    magic = read_token()
    if magic != b"P6":
        raise ValueError(f"{path}: expected P6 PPM, got {magic!r}")
    width = int(read_token())
    height = int(read_token())
    max_value = int(read_token())
    if max_value != 255:
        raise ValueError(f"{path}: unsupported PPM max value {max_value}")
    while pos < len(data) and data[pos] in b" \t\r\n":
        pos += 1

    pixels = data[pos:]
    expected = width * height * 3
    if len(pixels) != expected:
        raise ValueError(f"{path}: expected {expected} RGB bytes, got {len(pixels)}")
    return RgbFrame(width, height, pixels)


def posterize_channel(value: int, bits: int) -> int:
    if bits >= 8:
        return value
    levels = (1 << bits) - 1
    return round(value * levels / 255) * 255 // levels


def posterize_frame(frame: RgbFrame, bits: int) -> RgbFrame:
    if bits >= 8:
        return frame

    out = bytearray(len(frame.pixels))
    for index, value in enumerate(frame.pixels):
        out[index] = posterize_channel(value, bits)
    return RgbFrame(frame.width, frame.height, bytes(out))


def extract_frames(gif_path: Path, temp_dir: Path, width: int, height: int,
                   posterize_bits: int) -> list[RgbFrame]:
    ffmpeg = shutil.which("ffmpeg")
    if ffmpeg is None:
        raise RuntimeError("ffmpeg is required to extract GIF frames")

    frame_pattern = str(temp_dir / "frame_%04d.ppm")
    vf = f"scale={width}:{height}:flags=lanczos,format=rgb24"
    subprocess.run(
        [ffmpeg, "-y", "-v", "error", "-i", str(gif_path), "-vf", vf, frame_pattern],
        check=True,
    )

    frames = [
        posterize_frame(parse_ppm(path), posterize_bits)
        for path in sorted(temp_dir.glob("frame_*.ppm"))
    ]
    if not frames:
        raise ValueError(f"{gif_path}: no frames extracted")
    return frames


def iter_colors(frame: RgbFrame):
    pixels = frame.pixels
    for pos in range(0, len(pixels), 3):
        yield pixels[pos], pixels[pos + 1], pixels[pos + 2]


def nearest_color_index(color: tuple[int, int, int], palette: Sequence[tuple[int, int, int]]) -> int:
    r, g, b = color
    best_index = 0
    best_distance = 1 << 62
    for index, (pr, pg, pb) in enumerate(palette):
        dr = r - pr
        dg = g - pg
        db = b - pb
        distance = dr * dr + dg * dg + db * db
        if distance < best_distance:
            best_distance = distance
            best_index = index
            if distance == 0:
                break
    return best_index


def build_palette(frames: Sequence[RgbFrame]) -> tuple[list[tuple[int, int, int]], dict[tuple[int, int, int], int]]:
    counter: collections.Counter[tuple[int, int, int]] = collections.Counter()
    for frame in frames:
        counter.update(iter_colors(frame))

    most_common = [color for color, _count in counter.most_common(MAX_COLORS)]
    palette = most_common[:MAX_COLORS]
    if not palette:
        palette = [(0, 0, 0)]

    exact_map = {color: index for index, color in enumerate(palette)}
    mapping: dict[tuple[int, int, int], int] = {}
    for color in counter:
        mapping[color] = exact_map.get(color, nearest_color_index(color, palette))
    return palette, mapping


def frame_to_indices(frame: RgbFrame, color_mapping: dict[tuple[int, int, int], int]) -> bytes:
    out = bytearray(frame.width * frame.height)
    pixels = frame.pixels
    for pixel_index, pos in enumerate(range(0, len(pixels), 3)):
        color = pixels[pos], pixels[pos + 1], pixels[pos + 2]
        out[pixel_index] = color_mapping[color]
    return bytes(out)


def rle_encode(values: bytes) -> bytes:
    out = bytearray()
    if not values:
        return bytes(out)

    current = values[0]
    count = 1
    for value in values[1:]:
        if value == current and count < 255:
            count += 1
            continue
        out.extend((count, current))
        current = value
        count = 1
    out.extend((count, current))
    return bytes(out)


def palette_bytes(palette: Sequence[tuple[int, int, int]]) -> bytes:
    out = bytearray()
    for r, g, b in palette[:MAX_COLORS]:
        out.extend((b, g, r, 0xFF))
    while len(out) < MAX_COLORS * 4:
        out.extend((0, 0, 0, 0))
    return bytes(out)


def build_frame_payload(frame: RgbFrame, indices: bytes, palette: Sequence[tuple[int, int, int]],
                        block_height: int) -> bytes:
    if frame.height % block_height != 0:
        blocks = (frame.height + block_height - 1) // block_height
    else:
        blocks = frame.height // block_height

    block_payloads: list[bytes] = []
    for block_index in range(blocks):
        start_row = block_index * block_height
        valid_rows = min(block_height, frame.height - start_row)
        block_indices = bytearray()
        for row in range(valid_rows):
            start = (start_row + row) * frame.width
            block_indices.extend(indices[start:start + frame.width])
        block_payloads.append(bytes((EAF_ENCODING_RLE,)) + rle_encode(block_indices))

    header = bytearray()
    header.extend(EAF_FRAME_PREFIX)
    header.append(EAF_BIT_DEPTH_8)
    header.extend(struct.pack("<HHHH", frame.width, frame.height, blocks, block_height))
    for block in block_payloads:
        header.extend(struct.pack("<I", len(block)))
    header.extend(palette_bytes(palette))
    for block in block_payloads:
        header.extend(block)
    return EAF_FRAME_MAGIC + bytes(header)


def checksum(data: bytes) -> int:
    return sum(data) & 0xFFFFFFFF


def build_eaf(frames: Sequence[RgbFrame], palette: Sequence[tuple[int, int, int]],
              color_mapping: dict[tuple[int, int, int], int], block_height: int) -> bytes:
    frame_payloads = [
        build_frame_payload(frame, frame_to_indices(frame, color_mapping), palette, block_height)
        for frame in frames
    ]

    table = bytearray()
    offset = 0
    for frame in frame_payloads:
        table.extend(struct.pack("<II", len(frame), offset))
        offset += len(frame)

    body = bytes(table) + b"".join(frame_payloads)
    return EAF_FILE_MAGIC + struct.pack("<III", len(frame_payloads), checksum(body), len(body)) + body


def output_for_input(input_path: Path, output_arg: Path, multiple_inputs: bool) -> Path:
    if not multiple_inputs and output_arg.suffix.lower() == ".eaf":
        output_arg.parent.mkdir(parents=True, exist_ok=True)
        return output_arg
    output_arg.mkdir(parents=True, exist_ok=True)
    return output_arg / f"{input_path.stem}.eaf"


def convert_one(gif_path: Path, output_path: Path, width: int, height: int,
                block_height: int, posterize_bits: int) -> None:
    with tempfile.TemporaryDirectory(prefix=f"gif-{gif_path.stem}-") as temp_name:
        frames = extract_frames(gif_path, Path(temp_name), width, height, posterize_bits)

    palette, mapping = build_palette(frames)
    eaf = build_eaf(frames, palette, mapping, block_height)
    output_path.write_bytes(eaf)
    print(
        f"{gif_path} -> {output_path} "
        f"({len(frames)} frames, {width}x{height}, {len(palette)} colors, "
        f"posterize_bits={posterize_bits})"
    )


def normalize_inputs(inputs: Sequence[str]) -> list[Path]:
    paths: list[Path] = []
    for item in inputs:
        path = Path(item)
        if path.is_dir():
            paths.extend(sorted(path.glob("*.gif")))
        else:
            paths.append(path)
    return paths


def main() -> int:
    parser = argparse.ArgumentParser(description="Convert GIF previews to ESP Emote .eaf resources")
    parser.add_argument("inputs", nargs="+", help="GIF files or directories")
    parser.add_argument("-o", "--output", default="/private/tmp/eaf-output",
                        help="Output EAF path for one input, or output directory")
    parser.add_argument("--width", type=int, default=DEFAULT_WIDTH)
    parser.add_argument("--height", type=int, default=DEFAULT_HEIGHT)
    parser.add_argument("--block-height", type=int, default=DEFAULT_BLOCK_HEIGHT)
    parser.add_argument("--posterize-bits", type=int, default=DEFAULT_POSTERIZE_BITS,
                        help="Color precision per RGB channel before palette/RLE encoding; 8 keeps input colors")
    parser.add_argument("--fps", type=int, default=DEFAULT_FPS,
                        help="Accepted for symmetry with eaf_to_gif; FPS is configured in emote.json")
    args = parser.parse_args()

    if args.width <= 0 or args.height <= 0:
        parser.error("width and height must be positive")
    if args.block_height <= 0:
        parser.error("block height must be positive")
    if not 1 <= args.posterize_bits <= 8:
        parser.error("posterize bits must be in range 1..8")

    inputs = normalize_inputs(args.inputs)
    if not inputs:
        parser.error("no GIF files found")

    multiple_inputs = len(inputs) > 1
    output_arg = Path(args.output)
    for gif_path in inputs:
        if not gif_path.exists():
            raise FileNotFoundError(gif_path)
        output_path = output_for_input(gif_path, output_arg, multiple_inputs)
        convert_one(gif_path, output_path, args.width, args.height,
                    args.block_height, args.posterize_bits)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
