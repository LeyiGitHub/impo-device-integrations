#!/usr/bin/env python3
"""
Build emote expression assets with runtime-updatable CustomWakeWord models.

The stock esp_emote_assets builder packages its bundled wakenet/srmodels.bin.
For CONFIG_USE_CUSTOM_WAKE_WORD we need the expression assets partition to
contain MultiNet models and an index.json multinet_model command table instead.
"""

import argparse
import importlib.util
import json
import os
import shutil
import subprocess
import sys


def load_module(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"Unable to load module {name} from {path}")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def ensure_dir(path):
    os.makedirs(path, exist_ok=True)


def load_resolution_config(emote_assets_path, resolution):
    config_path = os.path.join(emote_assets_path, resolution, "config.json")
    if not os.path.exists(config_path):
        raise FileNotFoundError(f"Resolution config not found: {config_path}")

    with open(config_path, "r", encoding="utf-8") as f:
        config = json.load(f)

    text_font = config.get("text_font", "none")
    emoji_collection = config.get("emoji_collection", "emoji_large")
    return text_font, emoji_collection


def generate_index_json(assets_dir, srmodels, text_font, emoji_collection,
                        icon_collection, layout_json, multinet_model):
    index_data = {
        "version": 1,
    }

    if srmodels:
        index_data["srmodels"] = srmodels
    if text_font:
        index_data["text_font"] = text_font
    if emoji_collection:
        index_data["emoji_collection"] = emoji_collection
    if icon_collection:
        index_data["icon_collection"] = icon_collection
    if layout_json:
        index_data["layout"] = layout_json
    if multinet_model:
        index_data["multinet_model"] = multinet_model

    index_path = os.path.join(assets_dir, "index.json")
    with open(index_path, "w", encoding="utf-8") as f:
        json.dump(index_data, f, indent=4, ensure_ascii=False)

    print(f"Generated index.json with MultiNet command table: {index_path}")


def build_multinet_info(default_assets, sdkconfig, multinet_model_names, multinet_model_paths):
    custom_wake_word_config = default_assets.read_custom_wake_word_from_sdkconfig(sdkconfig)
    if not custom_wake_word_config:
        raise RuntimeError("CONFIG_USE_CUSTOM_WAKE_WORD is enabled but custom wake word config is incomplete")
    if not multinet_model_paths:
        raise RuntimeError("CONFIG_USE_CUSTOM_WAKE_WORD is enabled but no MultiNet model path was found")

    language = default_assets.get_language_from_multinet_models(multinet_model_names)
    commands = [
        {
            "command": custom_wake_word_config["wake_word"],
            "text": custom_wake_word_config["display"],
            "action": "wake",
        }
    ]
    commands.extend(default_assets.build_default_local_commands(language))

    return {
        "language": language,
        "duration": 3000,
        "threshold": custom_wake_word_config["threshold"],
        "commands": commands,
    }


def main():
    parser = argparse.ArgumentParser(description="Build expression assets with CustomWakeWord runtime support")
    parser.add_argument("--sdkconfig", required=True, help="Path to sdkconfig")
    parser.add_argument("--output", required=True, help="Output expression_assets.bin path")
    parser.add_argument("--resolution", required=True, help="Emote asset resolution, e.g. 360_360")
    parser.add_argument("--name_length", default="32", help="Asset name length")
    parser.add_argument("--esp_sr_model_path", required=True, help="Path to esp-sr model directory")
    parser.add_argument("--emote_assets_path", required=True, help="Path to esp_emote_assets component")
    parser.add_argument("--project_dir", required=True, help="Project root directory")
    args = parser.parse_args()
    args.output = os.path.abspath(args.output)
    args.esp_sr_model_path = os.path.abspath(args.esp_sr_model_path)
    args.emote_assets_path = os.path.abspath(args.emote_assets_path)
    args.project_dir = os.path.abspath(args.project_dir)

    script_dir = os.path.dirname(os.path.abspath(__file__))
    default_assets = load_module(
        "build_default_assets",
        os.path.join(script_dir, "build_default_assets.py"),
    )
    emote_build = load_module(
        "emote_spiffs_build",
        os.path.join(args.emote_assets_path, "scripts", "spiffs_assets", "build.py"),
    )

    wake_word_config = default_assets.read_wake_word_type_from_sdkconfig(args.sdkconfig)
    if not wake_word_config.get("use_custom_wake_word"):
        raise RuntimeError("This builder is only intended for CONFIG_USE_CUSTOM_WAKE_WORD=y")

    multinet_model_names = default_assets.read_multinet_from_sdkconfig(args.sdkconfig)
    if not multinet_model_names:
        raise RuntimeError("No CONFIG_SR_MN_* MultiNet model is selected")

    multinet_model_paths = default_assets.get_multinet_model_paths(
        multinet_model_names,
        args.esp_sr_model_path,
    )
    multinet_model = build_multinet_info(
        default_assets,
        args.sdkconfig,
        multinet_model_names,
        multinet_model_paths,
    )

    text_font, emoji_collection = load_resolution_config(args.emote_assets_path, args.resolution)
    temp_build_dir = os.path.join(os.path.dirname(os.path.abspath(args.output)), "expression_wake_build")
    assets_dir = os.path.join(temp_build_dir, "assets")

    if os.path.exists(temp_build_dir):
        shutil.rmtree(temp_build_dir)
    ensure_dir(assets_dir)

    print("Building expression assets with runtime wake word support...")
    print(f"  sdkconfig: {args.sdkconfig}")
    print(f"  resolution: {args.resolution}")
    print(f"  text_font: {text_font}")
    print(f"  emoji_collection: {emoji_collection}")
    print(f"  multinet models: {', '.join(multinet_model_names)}")
    print(f"  wake command: {multinet_model['commands'][0]['command']} ({multinet_model['commands'][0]['text']})")

    srmodels = default_assets.process_sr_models(
        [],
        multinet_model_paths,
        temp_build_dir,
        assets_dir,
    )

    text_font_file = None
    if text_font != "none":
        text_font_file = os.path.join(args.emote_assets_path, "font", f"{text_font}.bin")
    text_font_asset = emote_build.process_text_font(text_font_file, assets_dir) if text_font_file else None

    resolution_dir = os.path.join(args.emote_assets_path, args.resolution)
    emoji_collection_dir = os.path.join(args.emote_assets_path, emoji_collection)
    emoji_items, icon_items, layout_json = emote_build.process_board_collection(
        resolution_dir,
        emoji_collection_dir,
        assets_dir,
    )

    generate_index_json(
        assets_dir,
        srmodels,
        text_font_asset,
        emoji_items,
        icon_items,
        layout_json,
        multinet_model,
    )

    config_path = emote_build.generate_config_json(temp_build_dir, assets_dir, args.name_length)
    spiffs_gen = os.path.join(args.emote_assets_path, "scripts", "spiffs_assets", "spiffs_assets_gen.py")
    subprocess.run(
        [sys.executable, spiffs_gen, "--config", config_path],
        check=True,
        cwd=os.path.dirname(spiffs_gen),
    )

    generated_assets = os.path.join(temp_build_dir, "output", "assets.bin")
    if not os.path.exists(generated_assets):
        raise RuntimeError(f"Generated assets file not found: {generated_assets}")

    ensure_dir(os.path.dirname(os.path.abspath(args.output)))
    shutil.copy2(generated_assets, args.output)
    print(f"Generated expression assets: {args.output}")
    print(f"Assets size: {os.path.getsize(args.output) / 1024:.2f}K")


if __name__ == "__main__":
    main()
