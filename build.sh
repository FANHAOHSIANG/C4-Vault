#!/bin/sh
set -eu
cd "$(dirname "$0")"
export GOFLAGS=-buildvcs=false
cmp trips.go win/trips.go
cmp vsm.go win/vsm.go
cmp resume.go win/resume.go
go vet .
go test ./...
app='build/mac/C4 Vault.app'
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources/engine" build/windows/engine
cp packaging/Info.plist "$app/Contents/Info.plist"
for path in engine/*; do
  if test -f "$path"; then
    cp "$path" "$app/Contents/Resources/engine/"
    cp "$path" build/windows/engine/
  fi
done
GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o "$app/Contents/MacOS/C4Vault" .
(cd win && GOOS=windows GOARCH=amd64 go build -trimpath -ldflags='-s -w -H=windowsgui' -o ../build/windows/C4Vault-Analysis.exe .)
if command -v codesign >/dev/null; then
  codesign --force --sign - "$app"
  codesign --verify --strict "$app"
elif command -v rcodesign >/dev/null; then
  rcodesign sign "$app"
else
  printf '%s\n' "Sign the Mac application before distribution." >&2
  exit 1
fi
