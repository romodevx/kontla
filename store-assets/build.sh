#!/usr/bin/env bash
# Regenerates every store image from the real app screens (fictitious data).
# Usage: bash store-assets/build.sh   (macOS: needs Flutter and sips)
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
mobile="$here/../mobile"
build="$here/_build"

# The golden tests whose screens the store images show.
screens=(
  test/features/home/inicio_golden_test.dart
  test/features/ai_assist/cobalto/ai_cobalto_golden_test.dart
  test/features/movements/movements_golden_test.dart
  test/features/tax_engine/cobalto_rd7_golden_test.dart
  test/features/annual/cobalto_rd8_golden_test.dart
)

rm -rf "$build"
cd "$mobile"
for device in phone ipad; do
  STORE_ASSETS=1 STORE_DEVICE="$device" flutter test --reporter=failures-only \
    --plain-name "light, text ×1.0" "${screens[@]}"
done
STORE_ASSETS=1 flutter test --reporter=failures-only test/store/

cd "$here"
rm -rf apple google-play splash raw kontla-store-assets.zip

# Screenshots and the feature graphic: JPEG (stores reject alpha).
while IFS= read -r png; do
  rel="${png#"$build/out/"}"
  case "$rel" in splash/*) continue ;; esac
  mkdir -p "$(dirname "$rel")"
  sips -s format jpeg -s formatOptions 92 "$png" --out "${rel%.png}.jpg" >/dev/null
done < <(find "$build/out" -name '*.png' | sort)

mkdir -p splash && cp "$build"/out/splash/*.png splash/

# Icons: the App Store icon as is (no alpha), Play's 512 scaled from it.
icon="$mobile/ios/Runner/Assets.xcassets/AppIcon.appiconset/Icon-App-1024x1024@1x.png"
mkdir -p apple/icon google-play/icon
cp "$icon" apple/icon/app-store-icon-1024.png
sips -z 512 512 "$icon" --out google-play/icon/play-icon-512.png >/dev/null

# Native iOS launch image (the K, light and dark).
cp "$build"/launch/*.png "$mobile/ios/Runner/Assets.xcassets/LaunchImage.imageset/"

# Unframed screens, for the web page or press.
mkdir -p raw/iphone raw/ipad
for shot in inicio_payable ai_review ai_advice_grounded movements_todos como_se_calcula anual; do
  cp "$build/raw/phone/${shot}_light_x1_0.png" raw/iphone/
  cp "$build/raw/ipad/${shot}_light_x1_0.png" raw/ipad/
done

# Checks: exact sizes and no alpha where the stores forbid it.
check() { # file width height alpha(yes|no|any)
  local w h a
  w=$(sips -g pixelWidth "$1" | awk '/pixelWidth/ {print $2}')
  h=$(sips -g pixelHeight "$1" | awk '/pixelHeight/ {print $2}')
  a=$(sips -g hasAlpha "$1" | awk '/hasAlpha/ {print $2}')
  [[ "$w" == "$2" && "$h" == "$3" ]] || { echo "bad size $1: ${w}x${h}" >&2; exit 1; }
  [[ "$4" == any || "$a" == "$4" ]] || { echo "alpha $a in $1" >&2; exit 1; }
}
for f in apple/iphone-6.9/*.jpg; do check "$f" 1320 2868 no; done
for f in apple/iphone-6.5/*.jpg; do check "$f" 1284 2778 no; done
for f in apple/iphone-6.1/*.jpg; do check "$f" 1206 2622 no; done
for f in apple/ipad-13/*.jpg; do check "$f" 2064 2752 no; done
for f in google-play/phone/*.jpg; do check "$f" 1080 1920 no; done
check google-play/feature-graphic-1024x500.jpg 1024 500 no
check apple/icon/app-store-icon-1024.png 1024 1024 no
check google-play/icon/play-icon-512.png 512 512 any

zip -qr kontla-store-assets.zip README.md apple google-play splash raw
echo "store assets ready: $here/kontla-store-assets.zip"
