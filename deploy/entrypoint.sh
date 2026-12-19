#!/bin/sh
# The image's entry point, and the `pixel-radio` command inside the container (docker exec -it pixel-radio
# pixel-radio user add NAME): started as root, it makes the data folder PUID:PGID's and runs the server as that
# user, so the files it writes on the host belong to whoever PUID names. Started as another user (compose `user:`),
# it runs the server as that user.
set -e
if [ "$(id -u)" = 0 ]; then
  uid=${PUID:-1000} gid=${PGID:-1000}
  tokdir=${WORKER_TOKEN_FILE:+$(dirname "$WORKER_TOKEN_FILE")}
  for d in "${DATA_DIR:-/data}" ${BACKUP_DIR:+"$BACKUP_DIR"} ${tokdir:+"$tokdir"}; do
    mkdir -p "$d"
    if [ "$(stat -c %u:%g "$d")" != "$uid:$gid" ]; then
      chown -R "$uid:$gid" "$d" 2>/dev/null || echo "pixel-radio: couldn't make $d belong to $uid:$gid; it must be writable by them" >&2
    fi
  done
  exec su-exec "$uid:$gid" /app/pixel-radio "$@"
fi
exec /app/pixel-radio "$@"
