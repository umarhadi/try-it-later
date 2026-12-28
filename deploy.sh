#!/bin/sh
# Puts Try It Later on its Sprite. Usage: ./deploy.sh ORG [SPRITE]
#
# Needs Go, flyctl 0.5.34 or later signed in as an organization admin, and a Sprite where Claude Code is signed in
# and which the GitHub connector allows, and the Box, Pinecone and Deepgram ones if you use them. Run it again to update: the data, the token and the timer stay.
set -eu
org=${1:?usage: ./deploy.sh ORG [SPRITE]}
sprite=${2:-try-it-later}
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
on() { fly sprites exec -s "$sprite" -o "$org" -- /bin/bash -lc "$1" </dev/null; }

echo "Building"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$tmp/app" .

on 'mkdir -p -m 700 ~/til/data && if command -v flock >/dev/null; then flock -n ~/til/data/lock true; fi' ||
  { echo "Something is being tried right now. Wait for it, or press Stop on the dashboard." >&2; exit 1; }

if ! on 'test -s ~/til/token'; then
  echo "Making a token that only works on Sprites whose name starts with bench-, for 45 days"
  (umask 077; fly sprites api -o "$org" /v1/tokens -X POST -H 'Sprites-Api-Version: 2026-12-01' -H 'Content-Type: application/json' -d '{
    "description": "try-it-later benches", "ttl": 3888000, "name_prefix": "bench-",
    "sprites": {"*": ["read", "create", "fork", "exec", "fs", "start", "stop", "checkpoint", "services", "destroy", "proxy"]}}' |
    sed -n 's/.*"token"[^"]*"\([^"]*\)".*/\1/p' > "$tmp/token")
  test -s "$tmp/token" || { echo "Fly.io gave no token. Are you an admin of $org?" >&2; exit 1; }
  fly sprites file push -s "$sprite" -o "$org" "$tmp/token" /home/sprite/til/token.new
  on 'cd ~/til && sudo chown sprite:sprite token.new && chmod 600 token.new && mv token.new token'
fi

echo "Copying"
fly sprites file push -s "$sprite" -o "$org" "$tmp/app" /home/sprite/til/app.new
on 'cd ~/til && sudo chown sprite:sprite app.new && chmod 755 app.new && mv app.new app'
fly sprites services register -s "$sprite" -o "$org" http --port 8080 --cwd /home/sprite/til \
  --env SPRITES_TOKEN_FILE=/home/sprite/til/token -- /bin/bash -lc 'exec ./app serve'
fly sprites services restart -s "$sprite" -o "$org" -y http

echo "Reading your Stars. The first time takes about a minute"
on 'cd ~/til && ./app stars'

if ! fly sprites automations get -o "$org" "$sprite" night >/dev/null 2>&1; then
  echo "Setting the timer: every night at 01:00 in Jakarta"
  fly sprites automations create -o "$org" "$sprite" night --cron '0 1 * * *' --timezone Asia/Jakarta \
    --exec --after sleep_if_woken --timeout 3h -- \
    /bin/bash -lc 'cd ~/til && SPRITES_TOKEN_FILE=~/til/token ./app night >> data/night.log 2>&1'
fi

cat <<END

Done. What is left is yours:
  ./set-password.sh $org $sprite
  fly sprites config update -o $org $sprite --url-auth public
  fly sprites url -o $org $sprite
END
