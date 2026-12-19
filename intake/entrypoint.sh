#!/bin/sh
# Started as root: make the data folder PUID:PGID's and run as that user (Claude Code refuses to run
# unattended as root). Started as another user (compose user:): run as it.
set -e
d=${INTAKE_DATA:-/data}
if [ "$(id -u)" = 0 ]; then
  uid=${PUID:-1000} gid=${PGID:-1000}
  mkdir -p "$d/home"
  if [ "$(stat -c %u:%g "$d")" != "$uid:$gid" ] || [ "$(stat -c %u:%g "$d/home")" != "$uid:$gid" ]; then
    chown -R "$uid:$gid" "$d" 2>/dev/null || echo "intake: couldn't make $d belong to $uid:$gid; it must be writable by them" >&2
  fi
  # A mount whose host folder didn't exist was made by Docker, owned by root: give it to the intake's user. Only an
  # empty folder, so the ownership of anything already there never changes.
  for m in "${MUSIC_LIBRARY:-/music}" "${INTAKE_INBOX:-/inbox}"; do
    if [ -d "$m" ] && [ "$(stat -c %u "$m")" = 0 ] && [ -z "$(ls -A "$m")" ]; then
      chown "$uid:$gid" "$m" 2>/dev/null && echo "intake: $m was an empty folder owned by root; it is now $uid:$gid's" >&2 || true
    fi
  done
  # Claude Code wants a named user with a home.
  getent group "$gid" >/dev/null || echo "intake:x:$gid:" >>/etc/group
  getent passwd "$uid" >/dev/null || echo "intake:x:$uid:$gid:music intake:$d/home:/bin/bash" >>/etc/passwd
  exec setpriv --reuid="$uid" --regid="$gid" --init-groups env HOME="$d/home" "$@"
fi
mkdir -p "$d/home"
exec "$@"
