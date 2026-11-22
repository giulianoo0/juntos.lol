#!/bin/sh
# Starts as root only to hand the data volume (and yt-dlp, which updates
# itself in place) to the unprivileged user, then drops to it for good.
set -eu
dir="${SS_WORKER_DATA_DIR:-/var/lib/ss-worker}"
mkdir -p "$dir"
chown -R ssworker:ssworker "$dir" /usr/local/bin/yt-dlp
exec setpriv --reuid=ssworker --regid=ssworker --init-groups --inh-caps=-all --bounding-set=-all --no-new-privs "$@"
