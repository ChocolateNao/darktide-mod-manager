#!/bin/bash
set -e
# Build universal macOS app (Intel + Apple Silicon)

echo "Building universal macOS app..."
wails3 task darwin:package:universal
echo "Build complete! Check bin/"
