#!/bin/sh
# Started as root: make the data folder PUID:PGID's and run as that user. Started as another user: run as it.
set -e
if [ "$(id -u)" = 0 ]; then
  uid=${PUID:-1000} gid=${PGID:-1000}
  d=${DATA_DIR:-/data}
  mkdir -p "$d"
  if [ "$(stat -c %u:%g "$d")" != "$uid:$gid" ]; then
    chown -R "$uid:$gid" "$d" 2>/dev/null || echo "analyzer: couldn't make $d belong to $uid:$gid; it must be writable by them" >&2
  fi
  exec setpriv --reuid="$uid" --regid="$gid" --clear-groups env HOME="$d" "$@"
fi
exec "$@"
