# shellcheck shell=sh
# Source this file after setting here to the recipe directory.
fetch_bdj_input() (
  name=$1
  dest=$2
  read -r sum url <<CHECKSUM
$(awk -v name="$name" 'substr($2, length($2) - length(name)) == "/" name { print }' "$here/build-inputs.sha256")
CHECKSUM
  if [ -z "$sum" ] || [ -z "$url" ]; then
    echo "No pinned BD-J input for $name" >&2
    exit 1
  fi
  if [ -n "${BDJ_INPUT_DIR:-}" ] && [ -f "$BDJ_INPUT_DIR/$name" ]; then
    cp "$BDJ_INPUT_DIR/$name" "$dest"
  else
    # Upstream mirrors (Maven Central, Savannah) rate-limit shared CI
    # runners with HTTP 429; back off long enough for the window to pass.
    curl -fsSL --retry 8 --retry-delay 15 --retry-max-time 600 --retry-all-errors "$url" -o "$dest"
  fi
  printf '%s  %s\n' "$sum" "$dest" | sha256sum -c -
)
