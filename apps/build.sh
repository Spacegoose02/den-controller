#!/bin/sh
# Builds the Windows and Linux apps into apps/out. Needs Go and makensis.
set -eu
cd "$(dirname "$0")/.."
VERSION=$(cat apps/VERSION)
OUT=$PWD/apps/out
ICO=$OUT/work/icon.ico
FLAGS="-s -w -X main.version=$VERSION"
WINRES=github.com/tc-hib/go-winres@v0.3.3
NFPM=github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2
rm -rf "$OUT"
mkdir -p "$OUT/work"
trap 'rm -f cmd/den-app/*.syso' EXIT

# Windows: the icon and version go into the program through a .syso file.
go run $WINRES make --in apps/windows/winres.json --out cmd/den-app/rsrc --arch amd64 --file-version "$VERSION" --product-version "$VERSION"
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$FLAGS -H windowsgui" -o "$OUT/work/app.exe" ./cmd/den-app
rm -f cmd/den-app/*.syso
go run $WINRES extract --dir "$OUT/work/res" "$OUT/work/app.exe"
mv "$OUT"/work/res/*.ico "$ICO"
makensis -V2 -WX "-DVERSION=$VERSION" "-DEXE=$OUT/work/app.exe" "-DICON=$ICO" "-DOUTFILE=$OUT/DenController-Setup.exe" apps/windows/installer.nsi

for ARCH in amd64 arm64; do
  W=$OUT/work/$ARCH/den-controller
  mkdir -p "$W"
  CGO_ENABLED=0 GOOS=linux GOARCH=$ARCH go build -trimpath -ldflags "$FLAGS" -o "$W/den-controller" ./cmd/den-app
  for KIND in deb rpm; do
    ARCH=$ARCH VERSION=$VERSION OUT=$W go run $NFPM package -f apps/linux/nfpm.yaml -p $KIND -t "$OUT/den-controller-linux-$ARCH.$KIND"
  done
  cp apps/linux/den-controller.desktop web/public/icons/icon.svg "$W/"
  tar -C "$OUT/work/$ARCH" -czf "$OUT/den-controller-linux-$ARCH.tar.gz" den-controller
done
rm -rf "$OUT/work"
ls -l "$OUT"
