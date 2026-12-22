#!/bin/bash
set -e
# Build for Linux (AMD64)

echo "Building for Linux (amd64)..."
wails3 task linux:build ARCH=amd64
echo "Build complete! Check bin/"
