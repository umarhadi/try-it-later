#!/bin/bash
# Sets the password that makes you the Owner. Usage: ./set-password.sh ORG [SPRITE]
# Only a salted, slow hash leaves this computer. It works at once, and every browser has to sign in again.
set -euo pipefail
org=${1:?usage: ./set-password.sh ORG [SPRITE]}
sprite=${2:-try-it-later}
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
read -rsp 'New password, at least 12 characters: ' first; echo
read -rsp 'The same again: ' second; echo
if [ "$first" != "$second" ]; then
  echo "Those are different. Nothing has changed." >&2
  exit 1
fi
printf '%s' "$first" | go run . password > "$tmp/password"
fly sprites file push -s "$sprite" -o "$org" "$tmp/password" /home/sprite/til/password.new
fly sprites exec -s "$sprite" -o "$org" -- /bin/bash -lc \
  'cd ~/til && sudo chown sprite:sprite password.new && chmod 600 password.new && mv password.new data/password' </dev/null
echo "Done. Sign in on the dashboard."
