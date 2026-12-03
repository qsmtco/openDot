#!/bin/sh
# Fail the image build when a wake-word asset is missing. Does not download.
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
exit "$missing"
