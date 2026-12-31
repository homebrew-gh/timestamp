#!/bin/sh
# Run the TimeStamp server CLI with the data folder on the package volume.
# `timestamp-run serve` is the daemon; the StartOS actions use the same wrapper for
# bootstrap, reclaim, backup, restore and check (those need the server stopped: one process per folder).
set -eu
: "${TIMESTAMP_DATA_DIR:=${TIMESTAMP_DATA:-/data/server}}"
mkdir -p "$TIMESTAMP_DATA_DIR"
chmod 700 "$TIMESTAMP_DATA_DIR"
export TIMESTAMP_DATA_DIR
export TIMESTAMP_DATA="$TIMESTAMP_DATA_DIR"
exec /usr/local/bin/timestamp "$@"
