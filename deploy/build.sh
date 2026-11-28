#!/bin/sh
# Builds everything into dist/, from Git Bash or Linux. Needs Go.
#   sh deploy/build.sh
# The Android app is built separately, on Windows: android\build.ps1.
set -eu
cd "$(dirname "$0")/.."
export CGO_ENABLED=0 GOARCH=amd64

# The server offers the Windows app for download, so that comes first.
echo "Windows backup app"
GOOS=windows go build -trimpath -ldflags="-s -w -H windowsgui" -o web/mediator-backup.exe ./cmd/mediator-backup

echo "Linux server"
mkdir -p dist
GOOS=linux go build -trimpath -ldflags="-s -w" -o dist/mediator-linux-amd64 .
cp web/mediator-backup.apk web/mediator-backup.exe dist/

sh deploy/package.sh
