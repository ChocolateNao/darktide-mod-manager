#!/bin/bash
set -e
# Build for Windows (AMD64)

echo "Building for Windows (amd64)..."
wails3 task windows:build ARCH=amd64
echo "Build complete! Check bin/"
