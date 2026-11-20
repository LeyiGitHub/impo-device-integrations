#!/usr/bin/env python3
"""
Debug and generate emote/GFX icon binary resources.

The emote image widget accepts a small custom binary format:

    12-byte gfx_image_header_t
    + RGB565 color plane
    + optional Alpha8 plane

This helper is intentionally practical rather than clever:

* inspect: print header and data-layout diagnostics for existing .bin files
* preview: render .bin files to PNG previews on your workstation
* convert: convert PNG icons to .bin, with noswap/swap16 variants
* test-card: generate a red/green/blue/yellow card for hardware color tests

Requires Pillow for PNG input/output.
"""

from __future__ import annotations

import argparse
import os
import struct
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Iterable, Sequence

try:
    from PIL import Image
except ImportError:  # pragma: no cover - user-facing CLI fallback
    Image = None


HEADER_SIZE = 12
HEADER_MAGIC = 0x19
GFX_COLOR_FORMAT_RGB565 = 0x04
GFX_COLOR_FORMAT_RGB565A8 = 0x0A
DEFAULT_BG = "#12171e"


@dataclass(frozen=True)
class EmoteBinHeader:
    magic: int
    color_format: int
    flags: int
    width: int
    height: int
    stride: int
    reserved: int

    @property
    def has_alpha(self) -> bool:
        return self.color_format == GFX_COLOR_FORMAT_RGB565A8

    @property
    def format_name(self) -> str:
        if self.color_format == GFX_COLOR_FORMAT_RGB565:
            return "RGB565"
        if self.color_format == GFX_COLOR_FORMAT_RGB565A8:
            return "RGB565A8"
        return f"UNKNOWN(0x{self.color_format:02x})"

    @property
    def rgb_plane_size(self) -> int:
        return self.width * self.height * 2

    @property
    def alpha_plane_size(self) -> int:
        return self.width * self.height if self.has_alpha else 0

    @property
    def expected_data_size(self) -> int:
        return self.rgb_plane_size + self.alpha_plane_size

    @property
    def expected_file_size(self) -> int:
        return HEADER_SIZE + self.expected_data_size


@dataclass(frozen=True)
class EmoteBinImage:
    path: Path
    header: EmoteBinHeader
    rgb_plane: bytes
    alpha_plane: bytes


@dataclass(frozen=True)
class RgbaImageData:
    width: int
    height: int
    pixels: list[tuple[int, int, int, int]]

    def resize_nearest(self, scale: int) -> "RgbaImageData":
        if scale <= 1:
            return self
        scaled: list[tuple[int, int, int, int]] = []
        for y in range(self.height):
            row = self.pixels[y * self.width:(y + 1) * self.width]
            expanded_row: list[tuple[int, int, int, int]] = []
            for pixel in row:
                expanded_row.extend([pixel] * scale)
            for _ in range(scale):
                scaled.extend(expanded_row)
        return RgbaImageData(self.width * scale, self.height * scale, scaled)


def require_pillow() -> None:
    if Image is None:
        print("Pillow is required. Try: python3 -m pip install Pillow", file=sys.stderr)
        raise SystemExit(2)


def parse_hex_color(value: str) -> tuple[int, int, int, int]:
    text = value.strip()
    if text.startswith("#"):
        text = text[1:]
    if len(text) == 6:
        r = int(text[0:2], 16)
        g = int(text[2:4], 16)
        b = int(text[4:6], 16)
        return r, g, b, 255
    if len(text) == 8:
        r = int(text[0:2], 16)
        g = int(text[2:4], 16)
        b = int(text[4:6], 16)
        a = int(text[6:8], 16)
        return r, g, b, a
    raise argparse.ArgumentTypeError("color must be #RRGGBB or #RRGGBBAA")


def rgb888_to_rgb565(r: int, g: int, b: int) -> int:
    return ((r >> 3) << 11) | ((g >> 2) << 5) | (b >> 3)


def rgb565_to_rgb888(value: int) -> tuple[int, int, int]:
    r = ((value >> 11) & 0x1F) * 255 // 31
    g = ((value >> 5) & 0x3F) * 255 // 63
    b = (value & 0x1F) * 255 // 31
    return r, g, b


def rgb565_to_bytes(value: int, swap16: bool) -> bytes:
    high = (value >> 8) & 0xFF
    low = value & 0xFF
    if swap16:
        return bytes((low, high))
    return bytes((high, low))


def bytes_to_rgb565(data: bytes, byte_order: str) -> int:
    if byte_order == "be":
        return (data[0] << 8) | data[1]
    if byte_order == "le":
        return data[0] | (data[1] << 8)
    raise ValueError(f"unsupported byte order: {byte_order}")


def pack_header(width: int, height: int, color_format: int) -> bytes:
    flags = 0
    stride = width * 3 if color_format == GFX_COLOR_FORMAT_RGB565A8 else width * 2
    reserved = 0
    word1 = HEADER_MAGIC | (color_format << 8) | (flags << 16)
    word2 = width | (height << 16)
    word3 = stride | (reserved << 16)
    return struct.pack("<III", word1, word2, word3)


def parse_header(data: bytes) -> EmoteBinHeader:
    if len(data) < HEADER_SIZE:
        raise ValueError("file is smaller than the 12-byte gfx image header")

    word1, word2, word3 = struct.unpack("<III", data[:HEADER_SIZE])
    return EmoteBinHeader(
        magic=word1 & 0xFF,
        color_format=(word1 >> 8) & 0xFF,
        flags=(word1 >> 16) & 0xFFFF,
        width=word2 & 0xFFFF,
        height=(word2 >> 16) & 0xFFFF,
        stride=word3 & 0xFFFF,
        reserved=(word3 >> 16) & 0xFFFF,
    )


def load_bin(path: Path) -> EmoteBinImage:
    data = path.read_bytes()
    header = parse_header(data)
    rgb_start = HEADER_SIZE
    rgb_end = rgb_start + header.rgb_plane_size
    alpha_end = rgb_end + header.alpha_plane_size
    if len(data) < alpha_end:
        raise ValueError(
            f"{path}: expected at least {alpha_end} bytes for {header.format_name}, got {len(data)}"
        )
    return EmoteBinImage(
        path=path,
        header=header,
        rgb_plane=data[rgb_start:rgb_end],
        alpha_plane=data[rgb_end:alpha_end],
    )


def blend_over_bg(rgba: tuple[int, int, int, int], bg: tuple[int, int, int, int]) -> tuple[int, int, int, int]:
    r, g, b, a = rgba
    br, bg_g, bb, _ = bg
    alpha = a / 255.0
    return (
        int(r * alpha + br * (1.0 - alpha)),
        int(g * alpha + bg_g * (1.0 - alpha)),
        int(b * alpha + bb * (1.0 - alpha)),
        255,
    )


def decode_to_image(bin_image: EmoteBinImage, byte_order: str, bg: tuple[int, int, int, int] | None) -> RgbaImageData:
    header = bin_image.header
    out = []
    pixel_count = header.width * header.height
    for index in range(pixel_count):
        rgb_offset = index * 2
        rgb565 = bytes_to_rgb565(bin_image.rgb_plane[rgb_offset:rgb_offset + 2], byte_order)
        r, g, b = rgb565_to_rgb888(rgb565)
        a = bin_image.alpha_plane[index] if header.has_alpha else 255
        rgba = (r, g, b, a)
        if bg is not None:
            rgba = blend_over_bg(rgba, bg)
        out.append(rgba)
    return RgbaImageData(header.width, header.height, out)


def save_rgba_image(image: RgbaImageData, output_path: Path, bg: tuple[int, int, int, int] | None = None) -> Path:
    if Image is not None and output_path.suffix.lower() == ".png":
        pil_image = Image.new("RGBA", (image.width, image.height), (0, 0, 0, 0))
        pil_image.putdata(image.pixels)
        pil_image.save(output_path)
        return output_path

    actual_path = output_path
    if actual_path.suffix.lower() == ".png":
        actual_path = actual_path.with_suffix(".ppm")

    composite_bg = bg if bg is not None else parse_hex_color(DEFAULT_BG)
    with actual_path.open("wb") as f:
        f.write(f"P6\n{image.width} {image.height}\n255\n".encode("ascii"))
        for pixel in image.pixels:
            r, g, b, _ = blend_over_bg(pixel, composite_bg)
            f.write(bytes((r, g, b)))
    return actual_path


def normalize_inputs(inputs: Sequence[str], suffixes: tuple[str, ...]) -> list[Path]:
    paths: list[Path] = []
    for item in inputs:
        path = Path(item)
        if path.is_dir():
            for suffix in suffixes:
                paths.extend(sorted(path.glob(f"*{suffix}")))
        else:
            paths.append(path)
    return paths


def ensure_output_dir(path: Path) -> None:
    path.mkdir(parents=True, exist_ok=True)


def convert_rgba_to_bin(
    image: RgbaImageData,
    output_path: Path,
    color_format: int,
    swap16: bool,
) -> None:
    rgb_plane = bytearray()
    alpha_plane = bytearray()
    for r, g, b, a in image.pixels:
        rgb_plane.extend(rgb565_to_bytes(rgb888_to_rgb565(r, g, b), swap16))
        if color_format == GFX_COLOR_FORMAT_RGB565A8:
            alpha_plane.append(a)

    output_path.write_bytes(pack_header(image.width, image.height, color_format) + bytes(rgb_plane) + bytes(alpha_plane))


def load_png_as_rgba(path: Path, resize: tuple[int, int] | None) -> RgbaImageData:
    require_pillow()
    image = Image.open(path).convert("RGBA")
    if resize is not None and image.size != resize:
        image = image.resize(resize, Image.Resampling.LANCZOS)
    return RgbaImageData(image.width, image.height, list(image.getdata()))


def inspect_files(paths: Iterable[Path], verbose: bool) -> int:
    exit_code = 0
    for path in paths:
        try:
            image = load_bin(path)
        except Exception as exc:  # noqa: BLE001 - CLI diagnostic
            print(f"{path}: ERROR: {exc}")
            exit_code = 1
            continue

        header = image.header
        actual_size = path.stat().st_size
        alpha_nonzero = sum(1 for value in image.alpha_plane if value) if header.has_alpha else header.width * header.height
        alpha_opaque = sum(1 for value in image.alpha_plane if value >= 250) if header.has_alpha else header.width * header.height
        size_ok = actual_size == header.expected_file_size
        magic_ok = header.magic == HEADER_MAGIC
        format_ok = header.color_format in (GFX_COLOR_FORMAT_RGB565, GFX_COLOR_FORMAT_RGB565A8)

        print(path)
        print(f"  format: {header.format_name} magic=0x{header.magic:02x} flags=0x{header.flags:04x}")
        print(f"  size: {header.width}x{header.height} stride={header.stride} file={actual_size} expected={header.expected_file_size}")
        print(f"  valid: magic={magic_ok} format={format_ok} size={size_ok}")
        print(f"  alpha: nonzero={alpha_nonzero} opaque={alpha_opaque}")

        if verbose:
            samples = []
            for index in range(header.width * header.height):
                alpha = image.alpha_plane[index] if header.has_alpha else 255
                if alpha < 180:
                    continue
                offset = index * 2
                raw = image.rgb_plane[offset:offset + 2]
                samples.append(raw.hex())
                if len(samples) >= 12:
                    break
            print(f"  first opaque raw rgb565 bytes: {samples}")
        print()
    return exit_code


def command_inspect(args: argparse.Namespace) -> int:
    paths = normalize_inputs(args.inputs, (".bin",))
    if not paths:
        print("No .bin files found", file=sys.stderr)
        return 1
    return inspect_files(paths, args.verbose)


def command_preview(args: argparse.Namespace) -> int:
    paths = normalize_inputs(args.inputs, (".bin",))
    if not paths:
        print("No .bin files found", file=sys.stderr)
        return 1

    output_dir = Path(args.output)
    ensure_output_dir(output_dir)
    bg = None if args.transparent else parse_hex_color(args.bg)

    for path in paths:
        bin_image = load_bin(path)
        orders = ["be", "le"] if args.both_orders else [args.byte_order]
        for order in orders:
            preview = decode_to_image(bin_image, order, bg)
            if args.scale != 1:
                preview = preview.resize_nearest(args.scale)
            suffix = order if args.both_orders else "preview"
            output_path = output_dir / f"{path.stem}.{suffix}.png"
            saved_path = save_rgba_image(preview, output_path, parse_hex_color(args.bg))
            print(saved_path)
    return 0


def command_convert(args: argparse.Namespace) -> int:
    require_pillow()
    inputs = normalize_inputs(args.inputs, (".png", ".PNG"))
    if not inputs:
        print("No PNG files found", file=sys.stderr)
        return 1

    output_dir = Path(args.output)
    ensure_output_dir(output_dir)
    color_format = GFX_COLOR_FORMAT_RGB565A8 if args.format == "rgb565a8" else GFX_COLOR_FORMAT_RGB565
    resize = tuple(args.resize) if args.resize else None

    variants: list[tuple[str, bool]]
    if args.both:
        variants = [("noswap", False), ("swap16", True)]
    else:
        variants = [("swap16" if args.swap16 else "noswap", args.swap16)]

    for input_path in inputs:
        rgba_image = load_png_as_rgba(input_path, resize)
        for suffix, swap16 in variants:
            out_name = f"{input_path.stem}.{suffix}.bin" if args.both else f"{input_path.stem}.bin"
            output_path = output_dir / out_name
            convert_rgba_to_bin(rgba_image, output_path, color_format, swap16)
            print(output_path)
            if args.preview:
                bin_image = load_bin(output_path)
                preview = decode_to_image(bin_image, "le" if swap16 else "be", parse_hex_color(args.bg))
                preview = preview.resize_nearest(args.preview_scale)
                preview_path = output_path.with_suffix(".preview.png")
                saved_path = save_rgba_image(preview, preview_path, parse_hex_color(args.bg))
                print(saved_path)
    return 0


def make_test_card(size: tuple[int, int]) -> RgbaImageData:
    width, height = size
    colors = [
        ("R", (255, 0, 0, 255)),
        ("G", (0, 255, 0, 255)),
        ("B", (0, 0, 255, 255)),
        ("Y", (255, 255, 0, 255)),
        ("W", (255, 255, 255, 255)),
    ]
    pixels: list[tuple[int, int, int, int]] = []
    for _y in range(height):
        for x in range(width):
            index = min(len(colors) - 1, x * len(colors) // width)
            pixels.append(colors[index][1])
    return RgbaImageData(width, height, pixels)


def command_test_card(args: argparse.Namespace) -> int:
    output_dir = Path(args.output)
    ensure_output_dir(output_dir)
    size = tuple(args.size)
    png_path = output_dir / "emote_rgb_test_card.png"
    image = make_test_card(size)
    saved_path = save_rgba_image(image, png_path, parse_hex_color(DEFAULT_BG))
    print(saved_path)

    if args.bins:
        for suffix, swap16 in (("noswap", False), ("swap16", True)):
            bin_path = output_dir / f"emote_rgb_test_card.{suffix}.bin"
            convert_rgba_to_bin(image, bin_path, GFX_COLOR_FORMAT_RGB565A8, swap16)
            print(bin_path)
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Debug emote/GFX RGB565/RGB565A8 icon binaries",
    )
    subparsers = parser.add_subparsers(dest="command", required=True)

    inspect_parser = subparsers.add_parser("inspect", help="Print .bin header and layout diagnostics")
    inspect_parser.add_argument("inputs", nargs="+", help=".bin file(s) or directories")
    inspect_parser.add_argument("-v", "--verbose", action="store_true", help="Print opaque RGB565 byte samples")
    inspect_parser.set_defaults(func=command_inspect)

    preview_parser = subparsers.add_parser("preview", help="Render .bin file(s) to PNG previews")
    preview_parser.add_argument("inputs", nargs="+", help=".bin file(s) or directories")
    preview_parser.add_argument("-o", "--output", default="/private/tmp/emote-icon-preview", help="Output directory")
    preview_parser.add_argument("--byte-order", choices=("be", "le"), default="be",
                                help="How to interpret RGB565 bytes for workstation preview")
    preview_parser.add_argument("--both-orders", action="store_true", help="Render both be and le previews")
    preview_parser.add_argument("--scale", type=int, default=8, help="Nearest-neighbor preview scale")
    preview_parser.add_argument("--bg", default=DEFAULT_BG, help="Preview background color")
    preview_parser.add_argument("--transparent", action="store_true", help="Keep preview transparent")
    preview_parser.set_defaults(func=command_preview)

    convert_parser = subparsers.add_parser("convert", help="Convert PNG icon(s) to emote .bin")
    convert_parser.add_argument("inputs", nargs="+", help="PNG file(s) or directories")
    convert_parser.add_argument("-o", "--output", default="/private/tmp/emote-icon-bin", help="Output directory")
    convert_parser.add_argument("--format", choices=("rgb565", "rgb565a8"), default="rgb565a8")
    convert_parser.add_argument("--swap16", action="store_true", help="Write RGB565 low byte first")
    convert_parser.add_argument("--both", action="store_true", help="Generate noswap and swap16 variants")
    convert_parser.add_argument("--resize", type=int, nargs=2, metavar=("W", "H"), help="Resize before converting")
    convert_parser.add_argument("--preview", action="store_true", help="Also emit local PNG previews")
    convert_parser.add_argument("--preview-scale", type=int, default=8)
    convert_parser.add_argument("--bg", default=DEFAULT_BG, help="Preview background color")
    convert_parser.set_defaults(func=command_convert)

    card_parser = subparsers.add_parser("test-card", help="Generate RGB/Y/W hardware color test card")
    card_parser.add_argument("-o", "--output", default="/private/tmp/emote-icon-test-card", help="Output directory")
    card_parser.add_argument("--size", type=int, nargs=2, default=(30, 30), metavar=("W", "H"))
    card_parser.add_argument("--bins", action="store_true", help="Also emit noswap/swap16 .bin variants")
    card_parser.set_defaults(func=command_test_card)

    return parser


def main(argv: Sequence[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    return args.func(args)


if __name__ == "__main__":
    raise SystemExit(main())
