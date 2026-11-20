#!/usr/bin/env python3
"""
Convert ESP Emote Animation Format (.eaf) files to GIF previews.

The local firmware only ships an EAF decoder, so this script mirrors the
decoder's file parsing for workstation-side inspection. It currently supports
the formats used by the bundled emoji_large resources: 8-bit palette frames
with RLE blocks. RAW blocks are also accepted for simple assets.
"""

from __future__ import annotations

import argparse
import shutil
import struct
import subprocess
import sys
import tempfile
from dataclasses import dataclass
from pathlib import Path
from typing import Sequence


EAF_FILE_MAGIC = b"\x89EAF"
AAF_FILE_MAGIC = b"\x89AAF"
EAF_FRAME_MAGIC = b"\x5a\x5a"
FRAME_TABLE_OFFSET = 16
ENCODING_RLE = 0
ENCODING_RAW = 5
DEFAULT_BG = "#12171e"


@dataclass(frozen=True)
class RgbImage:
    width: int
    height: int
    pixels: bytes


@dataclass(frozen=True)
class FrameInfo:
    width: int
    height: int
    bit_depth: int
    blocks: int
    block_height: int


def parse_hex_color(value: str) -> tuple[int, int, int]:
    text = value.strip()
    if text.startswith("#"):
        text = text[1:]
    if len(text) != 6:
        raise argparse.ArgumentTypeError("background color must be #RRGGBB")
    return int(text[0:2], 16), int(text[2:4], 16), int(text[4:6], 16)


def rgb565_to_rgb888(value: int) -> tuple[int, int, int]:
    r = ((value >> 11) & 0x1F) * 255 // 31
    g = ((value >> 5) & 0x3F) * 255 // 63
    b = (value & 0x1F) * 255 // 31
    return r, g, b


def palette_to_rgb(palette: bytes, bg: tuple[int, int, int]) -> list[tuple[int, int, int]]:
    colors: list[tuple[int, int, int]] = []
    for offset in range(0, len(palette), 4):
        b, g, r, a = palette[offset:offset + 4]
        if b == 0 and g == 0 and r == 0 and a == 0:
            colors.append(bg)
            continue
        rgb565 = ((r & 0xF8) << 8) | ((g & 0xFC) << 3) | ((b & 0xF8) >> 3)
        colors.append(rgb565_to_rgb888(rgb565))
    return colors


def decode_rle(data: bytes, max_size: int) -> bytes:
    out = bytearray()
    pos = 0
    while pos + 1 <= len(data):
        repeat_count = data[pos]
        repeat_value = data[pos + 1]
        pos += 2
        out.extend([repeat_value] * repeat_count)
        if len(out) > max_size:
            raise ValueError(f"RLE output overflow: {len(out)} > {max_size}")
    return bytes(out)


def decode_block(block_data: bytes, max_size: int) -> bytes:
    if not block_data:
        raise ValueError("empty block")

    encoding = block_data[0]
    payload = block_data[1:]
    if encoding == ENCODING_RLE:
        return decode_rle(payload, max_size)
    if encoding == ENCODING_RAW:
        return payload[:max_size]
    raise ValueError(f"unsupported EAF block encoding: {encoding}")


def parse_frame(payload: bytes, bg: tuple[int, int, int]) -> RgbImage | None:
    frame_type = payload[:2]
    if frame_type == b"_C":
        return None
    if frame_type != b"_S":
        raise ValueError(f"unsupported frame type: {frame_type!r}")

    bit_depth = payload[9]
    width, height, blocks, block_height = struct.unpack_from("<HHHH", payload, 10)
    info = FrameInfo(width=width, height=height, bit_depth=bit_depth, blocks=blocks, block_height=block_height)

    block_lens_offset = 18
    block_lens = [
        struct.unpack_from("<I", payload, block_lens_offset + index * 4)[0]
        for index in range(info.blocks)
    ]

    if info.bit_depth == 8:
        palette_size = 256 * 4
        palette_offset = block_lens_offset + info.blocks * 4
        palette = payload[palette_offset:palette_offset + palette_size]
        colors = palette_to_rgb(palette, bg)
        data_offset = palette_offset + palette_size

        rows = bytearray(info.width * info.height * 3)
        cursor = data_offset
        for block_index, block_len in enumerate(block_lens):
            block = payload[cursor:cursor + block_len]
            cursor += block_len
            decoded = decode_block(block, info.width * info.block_height)
            valid_rows = min(info.block_height, info.height - block_index * info.block_height)
            valid_size = info.width * valid_rows
            if len(decoded) < valid_size:
                raise ValueError(f"decoded block underflow: {len(decoded)} < {valid_size}")
            for y in range(valid_rows):
                dst_y = block_index * info.block_height + y
                for x in range(info.width):
                    color_index = decoded[y * info.width + x]
                    r, g, b = colors[color_index]
                    dst = (dst_y * info.width + x) * 3
                    rows[dst:dst + 3] = bytes((r, g, b))
        return RgbImage(info.width, info.height, bytes(rows))

    if info.bit_depth == 24:
        data_offset = block_lens_offset + info.blocks * 4
        rows = bytearray(info.width * info.height * 3)
        cursor = data_offset
        for block_index, block_len in enumerate(block_lens):
            block = payload[cursor:cursor + block_len]
            cursor += block_len
            decoded = decode_block(block, info.width * info.block_height * 2)
            valid_rows = min(info.block_height, info.height - block_index * info.block_height)
            valid_size = info.width * valid_rows * 2
            if len(decoded) < valid_size:
                raise ValueError(f"decoded block underflow: {len(decoded)} < {valid_size}")
            for y in range(valid_rows):
                dst_y = block_index * info.block_height + y
                for x in range(info.width):
                    src = (y * info.width + x) * 2
                    value = decoded[src] | (decoded[src + 1] << 8)
                    r, g, b = rgb565_to_rgb888(value)
                    dst = (dst_y * info.width + x) * 3
                    rows[dst:dst + 3] = bytes((r, g, b))
        return RgbImage(info.width, info.height, bytes(rows))

    raise ValueError(f"unsupported EAF bit depth: {info.bit_depth}")


def decode_eaf(path: Path, bg: tuple[int, int, int]) -> list[RgbImage]:
    data = path.read_bytes()
    if data[:4] not in (EAF_FILE_MAGIC, AAF_FILE_MAGIC):
        raise ValueError(f"{path}: bad EAF file magic")

    total_frames = struct.unpack_from("<I", data, 4)[0]
    frame_table_start = FRAME_TABLE_OFFSET
    frame_data_start = FRAME_TABLE_OFFSET + total_frames * 8
    frames: list[RgbImage] = []

    for index in range(total_frames):
        frame_size, frame_offset = struct.unpack_from("<II", data, frame_table_start + index * 8)
        frame = data[frame_data_start + frame_offset:frame_data_start + frame_offset + frame_size]
        if frame[:2] != EAF_FRAME_MAGIC:
            raise ValueError(f"{path}: frame {index} has bad magic")
        decoded = parse_frame(frame[2:], bg)
        if decoded is not None:
            frames.append(decoded)

    if not frames:
        raise ValueError(f"{path}: no image frames decoded")
    return frames


def write_ppm(image: RgbImage, path: Path) -> None:
    with path.open("wb") as f:
        f.write(f"P6\n{image.width} {image.height}\n255\n".encode("ascii"))
        f.write(image.pixels)


def run_ffmpeg(frames_dir: Path, fps: int, output_path: Path) -> None:
    ffmpeg = shutil.which("ffmpeg")
    if ffmpeg is None:
        raise RuntimeError("ffmpeg is required to build GIF output")

    palette_path = frames_dir / "palette.png"
    frame_pattern = str(frames_dir / "frame_%04d.ppm")
    subprocess.run(
        [ffmpeg, "-y", "-v", "error", "-framerate", str(fps), "-i", frame_pattern,
         "-vf", "palettegen", str(palette_path)],
        check=True,
    )
    subprocess.run(
        [ffmpeg, "-y", "-v", "error", "-framerate", str(fps), "-i", frame_pattern,
         "-i", str(palette_path), "-lavfi", "paletteuse", "-loop", "0", str(output_path)],
        check=True,
    )


def output_for_input(input_path: Path, output_arg: Path, multiple_inputs: bool) -> Path:
    if not multiple_inputs and output_arg.suffix.lower() == ".gif":
        output_arg.parent.mkdir(parents=True, exist_ok=True)
        return output_arg
    output_arg.mkdir(parents=True, exist_ok=True)
    return output_arg / f"{input_path.stem}.gif"


def convert_one(input_path: Path, output_path: Path, fps: int,
                bg: tuple[int, int, int], keep_frames: bool) -> None:
    frames = decode_eaf(input_path, bg)

    if keep_frames:
        frames_dir = output_path.with_suffix(".frames")
        if frames_dir.exists():
            shutil.rmtree(frames_dir)
        frames_dir.mkdir(parents=True)
        temp_context = None
    else:
        temp_context = tempfile.TemporaryDirectory(prefix=f"eaf-{input_path.stem}-")
        frames_dir = Path(temp_context.name)

    try:
        for index, frame in enumerate(frames):
            write_ppm(frame, frames_dir / f"frame_{index:04d}.ppm")
        run_ffmpeg(frames_dir, fps, output_path)
    finally:
        if temp_context is not None:
            temp_context.cleanup()

    print(f"{input_path} -> {output_path} ({len(frames)} frames @ {fps}fps)")


def normalize_inputs(inputs: Sequence[str]) -> list[Path]:
    paths: list[Path] = []
    for item in inputs:
        path = Path(item)
        if path.is_dir():
            paths.extend(sorted(path.glob("*.eaf")))
        else:
            paths.append(path)
    return paths


def main() -> int:
    parser = argparse.ArgumentParser(description="Convert ESP Emote .eaf animations to GIF previews")
    parser.add_argument("inputs", nargs="+", help="EAF files or directories")
    parser.add_argument("-o", "--output", default="/private/tmp/eaf-gif-preview",
                        help="Output GIF path for one input, or output directory")
    parser.add_argument("--fps", type=int, default=20, help="GIF frame rate")
    parser.add_argument("--bg", type=parse_hex_color, default=parse_hex_color(DEFAULT_BG),
                        help="Background color for transparent palette entries")
    parser.add_argument("--keep-frames", action="store_true",
                        help="Keep intermediate PPM frames beside each output GIF")
    args = parser.parse_args()

    inputs = normalize_inputs(args.inputs)
    if not inputs:
        parser.error("no EAF files found")
    if args.fps <= 0:
        parser.error("--fps must be positive")

    multiple_inputs = len(inputs) > 1
    output_arg = Path(args.output)
    for input_path in inputs:
        if not input_path.exists():
            raise FileNotFoundError(input_path)
        output_path = output_for_input(input_path, output_arg, multiple_inputs)
        convert_one(input_path, output_path, args.fps, args.bg, args.keep_frames)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
