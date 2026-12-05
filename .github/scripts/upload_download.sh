#!/usr/bin/env bash
set -euo pipefail

FILE="${1:?Usage: upload_download.sh <downloaded-file>}"
RELEASE_TAG="${RELEASE_TAG:?RELEASE_TAG is required}"

if [[ ! -f "$FILE" ]]; then
  echo "Downloaded file not found: $FILE" >&2
  exit 1
fi

LIMIT=$((1900 * 1024 * 1024))
TARGET=$((1700 * 1024 * 1024))
SIZE=$(stat -c%s "$FILE")

if (( SIZE >= LIMIT )); then
  DURATION=$(ffprobe -v error -show_entries format=duration \
    -of default=noprint_wrappers=1:nokey=1 "$FILE")
  SEG_TIME=$(awk -v d="$DURATION" -v s="$SIZE" -v t="$TARGET" \
    'BEGIN { st = d * (t / s); if (st < 10) st = 10; printf "%.2f", st }')

  OUTPUT_PREFIX="${FILE%.*}_part_"
  echo "Splitting oversized file: $FILE"
  ffmpeg -hide_banner -loglevel info -i "$FILE" -c copy \
    -f segment -segment_format matroska -segment_time "$SEG_TIME" \
    -reset_timestamps 1 "${OUTPUT_PREFIX}%03d.mkv"
  rm -f "$FILE"

  shopt -s nullglob
  PARTS=("${OUTPUT_PREFIX}"*.mkv)
  if (( ${#PARTS[@]} == 0 )); then
    echo "No split segments were created for $FILE" >&2
    exit 1
  fi
  for PART in "${PARTS[@]}"; do
    echo "Uploading completed segment: $PART"
    gh release upload "$RELEASE_TAG" "$PART" --clobber
  done
else
  echo "Uploading completed video: $FILE"
  gh release upload "$RELEASE_TAG" "$FILE" --clobber
fi
