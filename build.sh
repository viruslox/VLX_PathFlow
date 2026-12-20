#!/bin/bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

IS_CI=false
if [ "${CI:-}" = "true" ] || [ -n "${GITHUB_ACTIONS:-}" ] || [ -d "/__w" ]; then
    IS_CI=true
fi

if [ "$EUID" -eq 0 ] && [ "$IS_CI" != "true" ]; then
    echo "Error: Please do not run this build script as root."
    exit 1
fi

if ! command -v go &> /dev/null; then
    echo "Error: go is not installed or not in PATH."
    exit 1
fi

TMP_FRONTEND=""
cleanup_build_temp() {
    [ -n "${TMP_FRONTEND:-}" ] && rm -rf "${TMP_FRONTEND}"
    if [ "$IS_CI" != "true" ]; then
        echo "Cleaning temporary build artifacts (keeping only clean repo + binaries)..."
        rm -rf frontend_app/node_modules/ frontend_app/dist/ frontend_app/.svelte-kit/ node_modules/ internal/ui/dist/
        find . \( -name "*.test" -o -name "*.out" -o -name "*.swp" -o -name "*~" -o -name ".DS_Store" -o -name ".goutputstream-*" \) -type f -delete 2>/dev/null || true
    fi
}
trap cleanup_build_temp EXIT

echo "Building VLX_PathFlow..."
go build -o ./VLX_PathFlow ./cmd/pathflow

echo "Building frontend assets..."
if command -v npm >/dev/null 2>&1 && [ -f frontend_app/package-lock.json ]; then
  if [ "$IS_CI" = "true" ]; then
    ( cd frontend_app && npm ci --no-fund --no-audit && npm run build )
    mkdir -p internal/ui/dist
    rm -rf internal/ui/dist/*
    cp -r frontend_app/dist/* internal/ui/dist/
  else
    TMP_FRONTEND="$(mktemp -d "${TMPDIR:-/tmp}/vlx_pathflow_ui.XXXXXX")"
    cp -r frontend_app/. "${TMP_FRONTEND}/"
    ( cd "${TMP_FRONTEND}" && npm ci --no-fund --no-audit && npm run build )
    mkdir -p internal/ui/dist
    rm -rf internal/ui/dist/*
    cp -r "${TMP_FRONTEND}/dist/"* internal/ui/dist/
    rm -rf "${TMP_FRONTEND}"
    TMP_FRONTEND=""
  fi
else
  echo "Notice: frontend_app/package-lock.json or npm not available; embedding placeholder internal/ui/dist."
  mkdir -p internal/ui/dist
  [ -f internal/ui/dist/index.html ] || echo "<!doctype html><html><body>VLX PathFlow frontend not yet built</body></html>" > internal/ui/dist/index.html
fi

echo "Building frontend server..."
go build -o ./VLX_PathFlow_frontend ./cmd/frontend

echo "Building unified deploy tool..."
go build -o ./deploy ./cmd/deploy

echo "Build complete. Executables: VLX_PathFlow, VLX_PathFlow_frontend, deploy"
