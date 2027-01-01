#!/usr/bin/env bash
# Restore a scripts/backup.sh backup (README, "Restoring a backup").
#
# Usage, as root (the archives and data/ hold files of root and of the tool user):
#   sudo scripts/restore.sh --existing <timestamp>   # into this installation, which holds data now
#   sudo scripts/restore.sh --new-host <timestamp>   # on a new host: nothing started yet, no data/ yet
#
#   <timestamp> names backups/artex-db-<timestamp>.sql.gz and backups/artex-data-<timestamp>.tar.gz, written by
#   one scripts/backup.sh --with-data run; backups/artex-skills-<timestamp>.tar.gz is restored too when present.
#
# Every stage stops the script at its first error (set -euo pipefail, psql ON_ERROR_STOP=1, explicit checks); the
# services then stay stopped and the last "== N." header printed names the failing stage. Nothing is deleted: the current
# database is backed up (--existing) or checked to be empty (--new-host) before it is dropped, and data/ and
# skills/ are moved aside with a timestamp, never removed.
set -euo pipefail
shopt -s inherit_errexit   # a failing command inside $(...) fails the script too
umask 077
cd "$(dirname "$0")/.."

usage() { sed -n '2,14p' "$0" | sed 's/^# \?//' >&2; exit 2; }
[ $# -eq 2 ] || usage
case "$1" in --existing|--new-host) MODE=${1#--} ;; *) usage ;; esac
TS=$2
case "$TS" in (''|*[!0-9A-Za-z-]*) echo "invalid timestamp: $TS" >&2; exit 2 ;; esac
NOW=$(date -u +%Y%m%dT%H%M%SZ)
DB_ARCHIVE="backups/artex-db-$TS.sql.gz"
DATA_ARCHIVE="backups/artex-data-$TS.tar.gz"
SKILLS_ARCHIVE="backups/artex-skills-$TS.tar.gz"

stage() { printf '\n== %s\n' "$*"; }
fail() { echo "restore stopped: $*" >&2; exit 1; }

stage "1. check the backup and .env"
[ "$(id -u)" -eq 0 ] || fail "run it as root (sudo scripts/restore.sh ...)"
[ -f .env ] || fail ".env is missing: put the .env of the installation that made the backup in place first"
set -a; . ./.env; set +a
[ -n "${POSTGRES_PASSWORD:-}" ] || fail "POSTGRES_PASSWORD is not set in .env"
PGUSER_NAME=${POSTGRES_USER:-artex}
PGDATABASE_NAME=${POSTGRES_DB:-artex}
gzip -t "$DB_ARCHIVE"
gzip -t "$DATA_ARCHIVE"
# The data archive must hold data/ and nothing else (the skills archive skills/): they are extracted at the root.
only_under() {   # only_under DIR ARCHIVE: every entry of ARCHIVE lies under DIR/, none has a .. component
  local list bad
  list=$(tar -tzf "$2")
  bad=$(printf '%s\n' "$list" | grep -cvE "^$1(/.*)?\$" || true)
  [ "$bad" = 0 ] || fail "$2 holds $bad entries outside $1/"
  bad=$(printf '%s\n' "$list" | grep -cE '(^|/)\.\.(/|$)' || true)
  [ "$bad" = 0 ] || fail "$2 holds $bad entries with a .. component"
}
only_under data "$DATA_ARCHIVE"
if [ -e "$SKILLS_ARCHIVE" ]; then gzip -t "$SKILLS_ARCHIVE"; only_under skills "$SKILLS_ARCHIVE"; fi
echo "backup $TS complete; database $PGDATABASE_NAME of user $PGUSER_NAME"

# The services that use the database: with the Signal override (example-deployment), artex-signal holds a
# connection too and is stopped and recreated with artex.
SERVICES="artex artex-runner"
ALL_SERVICES=$(docker compose config --services)
if grep -qx artex-signal <<<"$ALL_SERVICES"; then SERVICES="$SERVICES artex-signal"; fi

pg() {   # pg CMD ARGS...: a client command in the postgres service, password from the environment
  PGPASSWORD="$POSTGRES_PASSWORD" docker compose exec -T -e PGPASSWORD postgres "$@"
}

if [ "$MODE" = existing ]; then
  stage "2. stop the services and this installation's task containers"
  [ -d data ] || fail "no data/ here: this is not an existing installation (use --new-host)"
  # shellcheck disable=SC2086 # one service name per word
  docker compose stop $SERVICES
  scripts/task-containers.sh stop

  stage "3. back up the current state into backups/before-restore-$NOW"
  # Absent only after an earlier run of this script that stopped between dropdb and createdb: create it empty, so
  # that the backup below (and this run) can go on.
  DBEXISTS=$(pg psql -X -v ON_ERROR_STOP=1 -At -U "$PGUSER_NAME" -d postgres \
    -c "SELECT count(*) FROM pg_database WHERE datname = '$PGDATABASE_NAME'")
  if [ "$DBEXISTS" != 1 ]; then
    pg createdb -U "$PGUSER_NAME" --maintenance-db=postgres "$PGDATABASE_NAME"
    echo "database $PGDATABASE_NAME did not exist (an earlier run stopped in stage 4): created empty"
  fi
  scripts/backup.sh --with-data --output-dir "backups/before-restore-$NOW"
  gzip -t "backups/before-restore-$NOW"/artex-db-*.sql.gz
  gzip -t "backups/before-restore-$NOW"/artex-data-*.tar.gz
  echo "state before the restore: backups/before-restore-$NOW"
else
  stage "2. new host: start only the database service"
  # artex must not start before data/ is back: on an empty database without data/secrets/evidence-id.key it would
  # create a new evidence key, and every public evidence ID would differ from the backed-up ones.
  # shellcheck disable=SC2086 # one service name per word
  EXISTING=$(docker compose ps -a -q $SERVICES)
  [ -z "$EXISTING" ] || fail "containers of $SERVICES exist: this is not a new host (use --existing)"
  docker compose up -d postgres
  # On a new volume the image first runs a temporary server for its initialisation, on the same socket; it is
  # ready only after "init process complete" (or "Skipping initialization" on a volume that already holds a cluster).
  READY=0
  for _ in $(seq 1 90); do
    PGLOG=$(docker compose logs --no-color postgres 2>&1)
    if grep -qE 'PostgreSQL init process complete|Skipping initialization' <<<"$PGLOG" \
      && pg pg_isready -q -U "$PGUSER_NAME" -d postgres >/dev/null 2>&1; then READY=1; break; fi
    sleep 2
  done
  [ "$READY" = 1 ] || fail "the database service did not become ready within 180 s: docker compose logs postgres"

  stage "3. new host: the database must be empty or absent (nothing to keep)"
  # Absent after an earlier run of this script that stopped between dropdb and createdb.
  DBEXISTS=$(pg psql -X -v ON_ERROR_STOP=1 -At -U "$PGUSER_NAME" -d postgres \
    -c "SELECT count(*) FROM pg_database WHERE datname = '$PGDATABASE_NAME'")
  if [ "$DBEXISTS" = 1 ]; then
  TABLES=$(pg psql -X -v ON_ERROR_STOP=1 -At -U "$PGUSER_NAME" -d "$PGDATABASE_NAME" \
    -c "SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r','p') AND n.nspname NOT IN ('pg_catalog','information_schema')")
  [ "$TABLES" = 0 ] || fail "database $PGDATABASE_NAME already holds $TABLES tables: this is not a new host (use --existing, which backs it up first)"
  echo "database $PGDATABASE_NAME is empty"
  else
  echo "database $PGDATABASE_NAME does not exist yet"
  fi
fi

restore_db() {
  # One transaction (-1): a failing statement leaves an empty database, so the script can simply be run again.
  pg dropdb --if-exists -U "$PGUSER_NAME" --maintenance-db=postgres "$PGDATABASE_NAME"
  pg createdb -U "$PGUSER_NAME" --maintenance-db=postgres "$PGDATABASE_NAME"
  gunzip -c "$DB_ARCHIVE" | pg psql -X -q -1 -v ON_ERROR_STOP=1 -U "$PGUSER_NAME" -d "$PGDATABASE_NAME" >/dev/null
  echo "database restored from $DB_ARCHIVE"
}

restore_data() {
  # Extracted first, so a failing or incomplete extraction leaves data/ as it was.
  STAGING="restore-staging-$NOW"
  mkdir "$STAGING"
  tar --numeric-owner -xzpf "$DATA_ARCHIVE" -C "$STAGING"
  [ -d "$STAGING/data" ] && [ ! -L "$STAGING/data" ] || fail "$DATA_ARCHIVE did not create a data/ directory (staging kept in $STAGING)"
  if [ -e "$SKILLS_ARCHIVE" ]; then
    tar --numeric-owner -xzpf "$SKILLS_ARCHIVE" -C "$STAGING"
    [ -d "$STAGING/skills" ] && [ ! -L "$STAGING/skills" ] || fail "$SKILLS_ARCHIVE did not create a skills/ directory (staging kept in $STAGING)"
  fi
  if [ -e data ] || [ -L data ]; then mv data "data.before-restore-$NOW"; echo "data/ moved to data.before-restore-$NOW"; fi
  mv "$STAGING/data" data
  if [ -d "$STAGING/skills" ]; then
    if [ -e skills ] || [ -L skills ]; then mv skills "skills.before-restore-$NOW"; echo "skills/ moved to skills.before-restore-$NOW"; fi
    mv "$STAGING/skills" skills
  fi
  rmdir "$STAGING"
  echo "data/ restored from $DATA_ARCHIVE"
}

# On a new host data/ comes first: with no service but postgres running it is harmless, and a failure in either
# stage then leaves an empty (or absent) database, so --new-host can simply be run again.
if [ "$MODE" = existing ]; then
  stage "4. the database, into a freshly created database"; restore_db
  stage "5. data/ (and skills/): extracted into a staging directory, then the current one moved aside"; restore_data
else
  stage "4. data/ (and skills/): extracted into a staging directory, then the current one moved aside"; restore_data
  stage "5. the database, into a freshly created database"; restore_db
fi

stage "6. recreate $SERVICES (a new JWT signing key ends every session) and check the start"
# shellcheck disable=SC2086 # one service name per word
docker compose up -d --force-recreate $SERVICES
# Waits for the listen line: it comes after the schema check and after the first-run-setup check.
LOGS=""
for _ in $(seq 1 150); do
  LOGS=$(docker compose logs --no-color artex 2>&1)
  if grep -q 'backend listening on' <<<"$LOGS"; then break; fi
  if [ -z "$(docker compose ps -q --status running artex)" ]; then break; fi   # exited: its log says why
  sleep 2
done
grep -E '\[schema\] drift|\[migrate\]' <<<"$LOGS" || true
grep -q 'backend listening on' <<<"$LOGS" || fail "artex did not start within 300 s: docker compose logs artex"
DRIFT=$(grep -o '\[schema\] drift: .*' <<<"$LOGS" | head -1 || true)
[ -n "$DRIFT" ] || fail "artex logged no [schema] drift line: docker compose logs artex"
case "$DRIFT" in "[schema] drift: none"*) ;; *) fail "artex reports schema drift: $DRIFT" ;; esac
if grep -q 'no administrator exists' <<<"$LOGS"; then
  fail "artex asks for first-run setup: it is connected to another database than $PGDATABASE_NAME (docs/schema-upgrade.md, \"Restores\")"
fi

printf '\nrestore complete\n'
if [ "$MODE" = existing ]; then
  echo "the state before it: backups/before-restore-$NOW and data.before-restore-$NOW"
  if [ -e "skills.before-restore-$NOW" ]; then echo "skills/ before it: skills.before-restore-$NOW"; fi
fi
