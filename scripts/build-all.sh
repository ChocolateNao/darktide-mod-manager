#!/bin/bash
set -e
# Build script for all desktop platforms

echo "Building for all platforms..."
echo "================================"

echo "Building for Windows (amd64)..."
wails3 task windows:build ARCH=amd64

echo "Building for Linux (amd64)..."
wails3 task linux:build ARCH=amd64

echo "Building for macOS (universal)..."
wails3 task darwin:package:universal

echo "================================"
echo "Build complete! Check bin/"
