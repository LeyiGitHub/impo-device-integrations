"""Convert the pinned TFLM Visual Wake Words model for the HA NumPy evaluator."""
import argparse
import hashlib
from pathlib import Path

import numpy as np
import tflite


def convert(source, target):
    raw = source.read_bytes()
    digest = hashlib.sha256(raw).hexdigest()
    if digest != "808cfdfc0cf3a6fa6f6fa26bfa379ea97c16d5db7334637766e39c3408502e9d":
        raise ValueError("Unexpected model. The evaluator supports the pinned person_detect model.")
    model = tflite.Model.GetRootAs(raw, 0)
    graph = model.Subgraphs(0)

    def tensor_values(tensor, dtype):
        buf = model.Buffers(tensor.Buffer()).DataAsNumpy()
        return np.frombuffer(buf, dtype).reshape(tensor.ShapeAsNumpy())

    out = {"source_sha256": digest}
    for i in [*range(27), 28]:
        op = graph.Operators(i)
        weight, bias = (graph.Tensors(op.Inputs(j)) for j in (1, 2))
        out[f"w{i}"] = tensor_values(weight, np.int8).squeeze()
        out[f"s{i}"] = weight.Quantization().ScaleAsNumpy()
        out[f"b{i}"] = tensor_values(bias, "<i4") * bias.Quantization().ScaleAsNumpy()
        q = graph.Tensors(op.Outputs(0)).Quantization()
        out[f"q{i}"] = np.array([q.Scale(0), q.ZeroPoint(0)])
        options = tflite.DepthwiseConv2DOptions() if i == 0 or i % 2 else tflite.Conv2DOptions()
        options.Init(op.BuiltinOptions().Bytes, op.BuiltinOptions().Pos)
        out[f"stride{i}"] = options.StrideH()
    np.savez_compressed(target, **out)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("model", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    convert(args.model, args.output)
