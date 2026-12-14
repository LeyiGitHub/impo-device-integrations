"""Visual Wake Words int8 MobileNet inference with the HA image's NumPy runtime."""
from pathlib import Path

import numpy as np
from PIL import Image


class PersonClassifier:
    def __init__(self):
        self.layers = []
        with np.load(Path(__file__).with_name("person_weights.npz")) as params:
            for i in [*range(27), 28]:
                depthwise = i == 0 or i % 2 == 1
                scale = params[f"s{i}"]
                weights = params[f"w{i}"].astype(np.float32)
                weights = weights * scale if depthwise else (weights * scale[:, None]).T
                self.layers.append((depthwise, weights, params[f"b{i}"].astype(np.float32),
                                    int(params[f"stride{i}"]), *params[f"q{i}"]))

    def score(self, image):
        pixels = np.asarray(Image.fromarray(image).resize((96, 96), Image.Resampling.BILINEAR))
        x = ((pixels.astype(np.float32) - 127) / 127.5)[:, :, None]
        for index, (depthwise, w, b, stride, scale, zero) in enumerate(self.layers):
            if index == 27:
                x = np.rint(x.mean(axis=(0, 1), keepdims=True) / previous_scale) * previous_scale
            if depthwise:
                height, width = x.shape[:2]
                # SAME padding for a 3x3 kernel; stride-two even axes pad at the end.
                top, left = (1 if stride == 1 or height % 2 else 0), (1 if stride == 1 or width % 2 else 0)
                x = np.pad(x, ((top, 1), (left, 1), (0, 0)))
                rows, cols = (height + stride - 1) // stride, (width + stride - 1) // stride
                y = np.zeros((rows, cols, len(b)), dtype=np.float32)
                for dy in range(3):
                    for dx in range(3):
                        y += x[dy:dy + rows * stride:stride, dx:dx + cols * stride:stride] * w[dy, dx]
                x = y + b
            else:
                x = x @ w + b
            if index != 27:
                np.clip(x, 0, 6, out=x)
            x = (np.clip(np.rint(x / np.float32(scale)) + zero, -128, 127) - zero).astype(np.float32) * np.float32(scale)
            previous_scale = np.float32(scale)
        logits = x.flatten()
        return float(1 / (1 + np.exp(logits[0] - logits[1])))
