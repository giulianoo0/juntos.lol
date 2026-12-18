#!/usr/bin/env bash
# Regera os PNGs da TV a partir dos SVGs desta pasta (rsvg-convert + magick).
# Sem canal alfa: a loja da LG e a da Samsung querem fundo sólido.
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p ../tizen ../webos

png() { rsvg-convert -w "$2" -h "$3" "$1" | magick - -alpha off "$4"; }

png icon.svg 512 512 ../tizen/icon.png
png icon.svg 80 80 ../webos/icon-80.png
png icon.svg 130 130 ../webos/icon-130.png
png splash.svg 1920 1080 ../webos/splash-1920x1080.png

# Android TV: o banner da tela inicial (320×180 em xhdpi) e o ícone das listas.
res=../../android/tv/src/main/res
mkdir -p "$res/drawable-xhdpi" "$res/mipmap-mdpi" "$res/mipmap-hdpi" "$res/mipmap-xhdpi" "$res/mipmap-xxhdpi" "$res/mipmap-xxxhdpi"
png banner.svg 320 180 "$res/drawable-xhdpi/banner.png"
png icon.svg 48 48 "$res/mipmap-mdpi/ic_launcher.png"
png icon.svg 72 72 "$res/mipmap-hdpi/ic_launcher.png"
png icon.svg 96 96 "$res/mipmap-xhdpi/ic_launcher.png"
png icon.svg 144 144 "$res/mipmap-xxhdpi/ic_launcher.png"
png icon.svg 192 192 "$res/mipmap-xxxhdpi/ic_launcher.png"
