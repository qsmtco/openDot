#!/bin/sh
# Fail the image build when a wake-word asset is missing or when
# silero_vad.onnx is still the raw published file that triggers SIGBUS on armv7.
# Does not download.
set -eu
dir=${1:?asset directory}
missing=0
for name in \
    melspectrogram.onnx \
    embedding_model.onnx \
    libonnxruntime.so \
    silero_vad.onnx \
    hey_jarvis_v0.1.onnx \
    alexa_v0.1.onnx \
    hey_mycroft_v0.1.onnx \
    hey_rhasspy_v0.1.onnx
do
    if [ ! -f "$dir/$name" ]; then
        echo "missing wake asset: $dir/$name" >&2
        missing=1
    fi
done

if [ -f "$dir/silero_vad.onnx" ] && command -v sha256sum >/dev/null 2>&1; then
    silero_sha=$(sha256sum "$dir/silero_vad.onnx" | awk '{print $1}')
    # Stock openWakeWord v0.5.1 silero_vad.onnx keeps raw_data at unaligned
    # protobuf offsets and crashes ONNX Runtime 1.19 on 32-bit ARM with SIGBUS.
    if [ "$silero_sha" = "a35ebf52fd3ce5f1469b2a36158dba761bc47b973ea3382b3186ca15b1f5af28" ]; then
        echo "unrewritten wake asset: $dir/silero_vad.onnx (run: python3 controller/tools/silero_typed.py $dir/silero_vad.onnx $dir/silero_vad.onnx)" >&2
        missing=1
    fi
fi

exit "$missing"
