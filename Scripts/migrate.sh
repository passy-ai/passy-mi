#!/usr/bin/env bash
#
# Move a Passy Mi install between machines.
#
#   Scripts/migrate.sh export /Volumes/USB/passy-move
#   Scripts/migrate.sh import /Volumes/USB/passy-move
#
# The state is files: settings.json, credentials/, one SQLite database, and a preferences
# plist. See docs/migrating-machines.md for what each one holds and what is deliberately left
# behind (caches and the log).
#
# PASSYBAR_CONFIG_DIR relocates the target of both verbs, which is how a move is rehearsed
# without touching the real install.
set -euo pipefail

MODE="${1:-}"
SRC="${2:-}"

CONFIG_DIR="${PASSYBAR_CONFIG_DIR:-$HOME/Library/Application Support/passybar}"
POOL_DIR="${PASSYBAR_CLI_PROXY_DIR:-$HOME/.cli-proxy-api}"
BUNDLE_ID="ai.passy.bar"

die() { printf '%s\n' "$*" >&2; exit 1; }
say() { printf '%s\n' "$*"; }

[ -n "$MODE" ] && [ -n "$SRC" ] || die "usage: migrate.sh export|import <directory>"

# A running gateway keeps the database open in WAL mode, and a copy taken underneath it can
# miss the newest commits. Nothing here is safe to do while the app is up.
app_running() {
	pgrep -x passybar >/dev/null 2>&1 && return 0
	local port
	port=$(python3 - "$CONFIG_DIR/settings.json" <<'PY' 2>/dev/null || echo ""
import json,sys
try:
    print(json.load(open(sys.argv[1])).get("port") or 3201)
except Exception:
    print(3201)
PY
)
	[ -n "$port" ] || return 1
	curl -s -m 1 "http://127.0.0.1:$port/health" >/dev/null 2>&1
}

refuse_if_running() {
	if app_running; then
		die "Passy Mi is running. Quit it first: osascript -e 'tell application \"Passy Mi\" to quit'"
	fi
}

sha() { shasum -a 256 "$1" | cut -d' ' -f1; }

# A consistent copy of a WAL database is SQLite's own job, not cp's.
#
# The copy is left in rollback-journal mode on purpose: a WAL database without its -shm cannot
# be opened read-only, so a copy in WAL mode would need a sidecar file carried beside it just
# to be inspected. The gateway turns it back to WAL the moment it opens it.
copy_db() {
	local from="$1" to="$2"
	rm -f "$to" "$to-wal" "$to-shm"
	sqlite3 "$from" ".backup '$to'" >/dev/null
	sqlite3 "$to" "pragma journal_mode=delete;" >/dev/null
	rm -f "$to-wal" "$to-shm"
	chmod 600 "$to"
}

# Read-only, so counting a file does not leave a WAL and an SHM beside a finished export.
count_rows() {
	sqlite3 -readonly "$1" "select (select count(*) from requests), (select count(*) from spans);" 2>/dev/null || echo "-, -"
}

do_export() {
	refuse_if_running
	[ -f "$CONFIG_DIR/settings.json" ] || die "no settings.json in $CONFIG_DIR"
	[ -f "$CONFIG_DIR/passy.db" ] || die "no passy.db in $CONFIG_DIR"

	mkdir -p "$SRC"
	chmod 700 "$SRC"

	# settings.json, as it stands, with the previous copy beside it for a damaged file later.
	cp -p "$CONFIG_DIR/settings.json" "$SRC/settings.json"
	chmod 600 "$SRC/settings.json"
	[ -f "$CONFIG_DIR/settings.json.bak" ] && cp -p "$CONFIG_DIR/settings.json.bak" "$SRC/settings.json.bak"

	# Every credential: provider keys under credentials/keys, subscription bundles at the root.
	# The modes are the protection, so they are preserved rather than re-created.
	if [ -d "$CONFIG_DIR/credentials" ]; then
		rm -rf "$SRC/credentials"
		mkdir -p "$SRC/credentials"
		chmod 700 "$SRC/credentials"
		(cd "$CONFIG_DIR" && tar -cf - credentials) | (cd "$SRC" && tar -xpf -)
	fi

	copy_db "$CONFIG_DIR/passy.db" "$SRC/passy.db"

	# The theme, the keyboard shortcut and the utility order, in the plist's own format.
	defaults export "$BUNDLE_ID" "$SRC/$BUNDLE_ID.plist" 2>/dev/null || true

	# The shared pool is not ours, and is only worth carrying to a machine that has none. The
	# import is what decides that; this is a read-only copy out.
	if [ -d "$POOL_DIR" ]; then
		mkdir -p "$SRC/pool"
		chmod 700 "$SRC/pool"
		find "$POOL_DIR" -maxdepth 1 -name '*.json' -exec cp -p {} "$SRC/pool/" \; 2>/dev/null || true
	fi

	{
		say "exported $(date -u +%Y-%m-%dT%H:%M:%SZ) from $CONFIG_DIR"
		say "rows: $(count_rows "$SRC/passy.db")"
		for f in settings.json settings.json.bak passy.db; do
			[ -f "$SRC/$f" ] && say "$(sha "$SRC/$f")  $f"
		done
		find "$SRC/credentials" -type f 2>/dev/null | sort | while read -r f; do
			say "$(sha "$f")  ${f#"$SRC/"}"
		done
	} >"$SRC/MANIFEST.txt"
	chmod 600 "$SRC/MANIFEST.txt"


	say "exported to $SRC"
	say "rows: $(count_rows "$SRC/passy.db")"
	say "database: $(du -h "$SRC/passy.db" | cut -f1), credentials: $(find "$SRC/credentials" -type f 2>/dev/null | wc -l | tr -d ' ') files"
}

do_import() {
	refuse_if_running
	[ -f "$SRC/settings.json" ] || die "no settings.json in $SRC"
	[ -f "$SRC/passy.db" ] || die "no passy.db in $SRC"

	# Nothing is written unless every file the manifest names is still the file it was.
	if [ -f "$SRC/MANIFEST.txt" ]; then
		while read -r want file; do
			# A checksum is 64 hex characters. The manifest's own header lines start with
			# other words, and "exported" begins with an e, which is a hex digit.
			[ "${#want}" -eq 64 ] || continue
			case "$want" in
			*[!0-9a-f]*) continue ;;
			esac
			if [ ! -f "$SRC/$file" ]; then
				[ "$file" = "settings.json.bak" ] && continue
				die "missing $file, the export is incomplete"
			fi
			got=$(sha "$SRC/$file")
			[ "$got" = "$want" ] || die "$file does not match the manifest (want $want, got $got)"
		done <"$SRC/MANIFEST.txt"
	fi

	mkdir -p "$CONFIG_DIR"
	chmod 700 "$CONFIG_DIR"

	# The live file is kept, not overwritten in place: an import onto a machine that already
	# has an install must be reversible with a rename.
	if [ -f "$CONFIG_DIR/settings.json" ]; then
		cp -p "$CONFIG_DIR/settings.json" "$CONFIG_DIR/settings.json.replaced"
	fi
	cp "$SRC/settings.json" "$CONFIG_DIR/settings.json"
	chmod 600 "$CONFIG_DIR/settings.json"

	if [ -d "$SRC/credentials" ]; then
		rm -rf "$CONFIG_DIR/credentials"
		(cd "$SRC" && tar -cf - credentials) | (cd "$CONFIG_DIR" && tar -xpf -)
		chmod 700 "$CONFIG_DIR/credentials"
		find "$CONFIG_DIR/credentials" -type f -exec chmod 600 {} \;
	fi

	copy_db "$SRC/passy.db" "$CONFIG_DIR/passy.db"

	if [ -f "$SRC/$BUNDLE_ID.plist" ] && [ "${1:-}" != "--no-prefs" ]; then
		defaults import "$BUNDLE_ID" "$SRC/$BUNDLE_ID.plist" >/dev/null 2>&1 || true
	fi

	# Only into an empty pool: a file already there may be newer than the export, and writing
	# over another tool's credential signs its owner out.
	if [ -d "$SRC/pool" ] && [ -d "$POOL_DIR" ] && [ -z "$(find "$POOL_DIR" -maxdepth 1 -name '*.json' -print -quit 2>/dev/null)" ]; then
		mkdir -p "$POOL_DIR"
		chmod 700 "$POOL_DIR"
		cp -p "$SRC"/pool/*.json "$POOL_DIR"/ 2>/dev/null || true
		say "credential pool copied into $POOL_DIR (was empty)"
	fi

	say "imported into $CONFIG_DIR"
	say "rows: $(count_rows "$CONFIG_DIR/passy.db")"
	say "credentials: $(find "$CONFIG_DIR/credentials" -type f 2>/dev/null | wc -l | tr -d ' ') files"
	say "next: open Passy Mi, then verify with --check-settings and /v1/keys"
}

case "$MODE" in
export) do_export ;;
import) do_import "${3:-}" ;;
*) die "usage: migrate.sh export|import <directory>" ;;
esac
