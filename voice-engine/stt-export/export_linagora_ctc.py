"""Export the CTC head of linagora/linto_stt_fr_fastconformer (115M, French, CC BY 4.0) to ONNX
for sherpa-onnx (`nemo_ctc`), in fp32 and int8.

Adapted from sherpa-onnx scripts/nemo/fast-conformer-hybrid-transducer-ctc/
export-onnx-ctc-non-streaming.py (Apache-2.0, Xiaomi Corp.).

    uv run --python 3.12 --with "nemo_toolkit[asr]" --with onnx --with onnxruntime \
        python voice-engine/stt-export/export_linagora_ctc.py --out <dir>

Writes <dir>/model.onnx, <dir>/model.int8.onnx and <dir>/tokens.txt.
"""

import argparse
from pathlib import Path

import nemo.collections.asr as nemo_asr
import onnx
import torch
from onnxruntime.quantization import QuantType, quantize_dynamic

MODEL = "linagora/linto_stt_fr_fastconformer"


def add_meta_data(filename: Path, meta_data: dict) -> None:
    model = onnx.load(str(filename))
    while len(model.metadata_props):
        model.metadata_props.pop()
    for key, value in meta_data.items():
        meta = model.metadata_props.add()
        meta.key = key
        meta.value = str(value)
    onnx.save(model, str(filename))


@torch.no_grad()
def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=True)

    asr_model = nemo_asr.models.ASRModel.from_pretrained(model_name=MODEL)
    print("preprocessor", asr_model.cfg.preprocessor)

    vocabulary = asr_model.joint.vocabulary
    with open(args.out / "tokens.txt", "w", encoding="utf-8") as f:
        for i, token in enumerate(vocabulary):
            f.write(f"{token} {i}\n")
        f.write(f"<blk> {len(vocabulary)}\n")

    asr_model.change_decoding_strategy(decoder_type="ctc")
    asr_model.eval()
    asr_model.set_export_config({"decoder_type": "ctc"})
    model_path = args.out / "model.onnx"
    asr_model.export(str(model_path))

    normalize_type = asr_model.cfg.preprocessor.normalize
    if normalize_type == "NA":
        normalize_type = ""
    add_meta_data(
        model_path,
        {
            "vocab_size": asr_model.decoder.vocab_size,
            "normalize_type": normalize_type,
            "subsampling_factor": 8,
            "model_type": "EncDecHybridRNNTCTCBPEModel",
            "version": "1",
            "model_author": "LINAGORA",
            "url": f"https://huggingface.co/{MODEL}",
            "comment": "Only the CTC branch is exported",
        },
    )
    quantize_dynamic(
        model_input=str(model_path),
        model_output=str(args.out / "model.int8.onnx"),
        weight_type=QuantType.QUInt8,
    )
    print("exported to", args.out)


if __name__ == "__main__":
    main()
