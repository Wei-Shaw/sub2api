#!/usr/bin/env bash
# Blue-green releases for the Docker Compose deployment. Read BLUEGREEN.md first.
#
#   ./bluegreen.sh init [--dry-run]
#        One-time switch of a running single-container deployment: the running app image becomes the
#        blue colour, then container "sub2api" is replaced by the proxy (requests are refused for a few
#        seconds, this one time).
#   ./bluegreen.sh status
#   ./bluegreen.sh deploy <image> [--dry-run] [--migrations-reviewed] [--force-frontend]
#        Start <image> (e.g. weishaw/sub2api:1.2.3; pulled if not present) as the idle colour, wait until
#        the proxy has it UP, set the old colour to DRAIN (no new requests reach it from then on), stop it
#        (it finishes its in-flight requests first) and set it back to READY. The stopped colour keeps its
#        image, so "rollback" can return to it.
#   ./bluegreen.sh rollback [--dry-run]
#        Start the stopped colour again (the previous version) and drain the current one.
#   ./bluegreen.sh restart [--dry-run]
#        Switch colours with the image running now, e.g. to apply a changed setting without interruption.
#        Afterwards both colours hold the current image: go back to an older one with "deploy <image>".
#
# deploy refuses when
#   - the new image adds database migrations. The new colour runs them on the shared database while the
#     old one still serves, so only additive ones are safe: read them, then pass --migrations-reviewed.
#     Destructive ones (dropping or renaming columns or tables) need a stop-start release instead.
#   - the frontend files differ and either version still answers a missing /assets/ file with the page
#     instead of 404: pages would break during the seconds both colours serve. --force-frontend accepts it.
#
# Settings (environment or .env):
#   SUB2API_READY_TIMEOUT       seconds to wait for the new colour (default 300)
#   SUB2API_AFTER_SWITCH_HOOK   shell command run when the frontend changed, right after the old colour
#                               stops getting requests, e.g. a CDN cache purge of the HTML pages
#   SUB2API_BLUEGREEN_PREFIX    container/service name prefix (default sub2api)
set -euo pipefail

cd "${SUB2API_DEPLOY_DIR:-$(dirname "$(readlink -f "$0")")}"

P=${SUB2API_BLUEGREEN_PREFIX:-sub2api}
REPO=sub2api-bluegreen
SOCK=/var/lib/haproxy/admin.sock
PROFILE=bluegreen-app
READY_TIMEOUT=${SUB2API_READY_TIMEOUT:-300}
HOOK=${SUB2API_AFTER_SWITCH_HOOK:-}

log() { echo "$(date -u +%FT%TZ) $*"; }
die() { log "ERROR: $*" >&2; exit 1; }
dc() { docker compose "$@"; }

# ------------------------------------------------------------------ inspection
role() { docker container inspect -f '{{index .Config.Labels "sub2api.role"}}' "$1" 2>/dev/null || true; }
# container -> "running|stopped|absent <image id>"
cstate() {
  local out
  if out=$(docker container inspect -f '{{if .State.Running}}running{{else}}stopped{{end}} {{.Image}}' "$1" 2>/dev/null) && [ -n "$out" ]; then
    echo "$out"
  else
    echo "absent -"
  fi
}
run_state() { cstate "$1" | cut -d' ' -f1; }
# image reference -> its id, or nothing
image_id() { grep -m1 '^sha256:' <<<"$(docker image inspect -f '{{.Id}}' "$1" 2>/dev/null)" || true; }
image_of() { cstate "$1" | cut -d' ' -f2; }
health() { docker exec "$1" wget -qO- -T 3 http://127.0.0.1:8080/health 2>/dev/null || true; }
# colour -> its status in the proxy's "app" backend (UP, DOWN, DRAIN, MAINT, ...)
proxy_status() {
  docker exec "$P" wget -qO- -T 3 'http://127.0.0.1:8404/stats;csv' 2>/dev/null \
    | awk -F, -v c="$1" '$1=="app" && $2==c {print $18}'
}
# colour ready|drain, in backend "app" only: app_assets must keep serving a draining colour's files.
# An admin DRAIN outlives the container, so a colour is set READY before it starts and after it stopped.
set_state() {
  local out
  out=$(echo "set server app/$1 state $2" | docker exec -i "$P" socat stdio "$SOCK" 2>&1 || true)
  [ -z "$(tr -d '[:space:]' <<<"$out")" ] || log "WARNING: the proxy answered '$out' to 'set server app/$1 state $2'"
}
# What the release checks need from an image, read from its binary in one throwaway container:
# the embedded migration file names, the frontend file names, and whether a missing /assets/ file gets
# the 404 (its body "asset not found"; versions without it answer with the SPA page).
image_facts() {
  docker run --rm --network none --entrypoint sh "$1" -c '
    b=/app/sub2api
    echo "#migrations"; grep -aoE "[0-9]{3}[a-z]?_[A-Za-z0-9_]+\.sql" "$b" | LC_ALL=C sort -u
    echo "#assets"; grep -aoE "assets/[A-Za-z0-9._-]+\.(js|css)" "$b" | LC_ALL=C sort -u
    echo "#asset-404"; grep -aqF "asset not found" "$b" && echo yes || echo no' 2>/dev/null || true
}
fact() { awk -v s="#$1" '/^#/ {on = ($0 == s); next} on' <<<"$2"; }

overlay_active() {
  grep -qx "$P-blue" <<<"$(dc --profile "$PROFILE" config --services 2>/dev/null)" \
    || die "the compose files in use do not include docker-compose.bluegreen.yml: add COMPOSE_FILE=docker-compose.yml:docker-compose.bluegreen.yml to .env (see BLUEGREEN.md)"
}
require_bluegreen() {
  [ "$(role "$P")" = proxy ] || die "container $P is not the blue-green proxy; run './bluegreen.sh init' first"
}
safe_arg() { [[ "$1" =~ ^[A-Za-z0-9._:/@-]+$ ]] || die "unexpected characters in '$1'"; }

wait_ready() { # colour: until it answers /health and the proxy has it UP
  local c=$1 i
  for i in $(seq 1 "$READY_TIMEOUT"); do
    if [[ "$(health "$P-$c")" == *'"ok"'* ]] && [ "$(proxy_status "$c")" = UP ]; then
      log "$P-$c answers /health and is UP in the proxy (${i}s)"
      return 0
    fi
    sleep 1
  done
  return 1
}

# ------------------------------------------------------------------ commands
cmd_status() {
  local mode=single-container
  [ "$(role "$P")" = proxy ] && mode=blue-green
  echo "mode: $mode"
  if [ "$mode" = single-container ]; then
    echo "  $P: $(cstate "$P" | awk '{print $1, substr($2, 8, 12)}')"
    return 0
  fi
  local c st id tag
  for c in blue green; do
    read -r st id <<<"$(cstate "$P-$c")"
    tag=$(image_id "$REPO:$c")
    printf '  %-6s %-8s %-13s proxy=%s%s\n' "$c" "$st" "${id:7:12}" "$(proxy_status "$c")" \
      "$([ -z "$tag" ] || [ "$tag" = "$id" ] || echo "  (starts as ${tag:7:12} next time)")"
  done
  echo "  health through the proxy: $(docker exec "$P" wget -qO- -T 5 http://127.0.0.1:8080/health 2>&1 || true)"
}

cmd_init() {
  local dry=$1
  [ "$(role "$P")" != proxy ] || die "already blue-green (container $P is the proxy)"
  [ "$(run_state "$P")" = running ] || die "container $P is not running; start the single-container deployment first"
  local c
  for c in blue green; do
    [ "$(run_state "$P-$c")" = absent ] || die "container $P-$c already exists"
  done
  overlay_active
  dc config -q
  local id; id=$(image_of "$P")
  log "running app image ${id:7:12} becomes $REPO:blue"
  if [ "$dry" = 1 ]; then
    log "dry run: would tag it, start $P-blue next to the running app, then replace container $P with the proxy"
    return 0
  fi
  docker tag "$id" "$REPO:blue"
  log "start $P-blue next to the running app"
  dc up -d --no-deps "$P-blue"
  local i ok=0
  for i in $(seq 1 "$READY_TIMEOUT"); do
    [[ "$(health "$P-blue")" == *'"ok"'* ]] && { ok=1; break; }
    sleep 1
  done
  if [ $ok != 1 ]; then
    docker logs --tail 50 "$P-blue" 2>&1 | tail -20
    dc stop "$P-blue" || true
    die "$P-blue did not answer /health within ${READY_TIMEOUT}s; nothing else was changed"
  fi
  log "$P-blue is healthy; replacing container $P with the proxy (requests are refused for a few seconds)"
  dc up -d --no-deps "$P"
  wait_ready blue || die "the proxy does not have $P-blue UP; check '$0 status' and 'docker logs $P'"
  log "done: blue-green is active, $P-blue serves through the proxy"
}

# cmd_switch TARGET KIND DRY REVIEWED FORCE
#   TARGET: an image, @stopped (rollback) or @current (restart); KIND: deploy | rollback | restart
cmd_switch() {
  local target=$1 kind=$2 dry=$3 reviewed=$4 force=$5
  require_bluegreen
  overlay_active
  local running="" c
  for c in blue green; do
    [ "$(run_state "$P-$c")" != running ] || running="$running $c"
  done
  running=${running# }
  [ "$(wc -w <<<"$running")" = 1 ] || die "expected exactly one running colour, found '${running}' (a switch still draining? see '$0 status')"
  local old=$running new
  new=$([ "$old" = blue ] && echo green || echo blue)
  local old_id new_id
  old_id=$(image_of "$P-$old")
  [ "$(proxy_status "$old")" = UP ] || log "WARNING: the running colour $old is $(proxy_status "$old") in the proxy, not UP"

  case "$target" in
    @current) new_id=$old_id ;;
    @stopped)
      [ "$(run_state "$P-$new")" = stopped ] || die "there is no stopped colour to roll back to"
      # The colour's tag, not its container: after an aborted deploy the container holds the image that
      # failed, while the tag was set back to the version before it.
      new_id=$(image_id "$REPO:$new")
      [ -n "$new_id" ] || new_id=$(image_of "$P-$new")
      [ "$new_id" != "$old_id" ] || die "the stopped colour holds the running image (after a restart); go back with 'deploy <image>'"
      ;;
    *)
      safe_arg "$target"
      new_id=$(image_id "$target")
      if [ -z "$new_id" ]; then
        log "pulling $target"
        docker pull -q "$target" >/dev/null || die "cannot pull $target"
        new_id=$(image_id "$target")
        [ -n "$new_id" ] || die "cannot find $target after pulling it"
      fi
      [ "$new_id" != "$old_id" ] || die "$old already runs ${new_id:7:12}; to switch colours with the same image use 'restart'"
      ;;
  esac
  log "$kind: $old ${old_id:7:12} -> $new ${new_id:7:12}"

  local frontend_changed=0
  if [ "$new_id" != "$old_id" ]; then
    local fo fn mo mn added removed
    log "reading migrations and frontend files of both images"
    fo=$(image_facts "$old_id"); fn=$(image_facts "$new_id")
    mo=$(fact migrations "$fo"); mn=$(fact migrations "$fn")
    if [ -z "$mo" ] || [ -z "$mn" ]; then
      log "WARNING: could not read the migrations of the images"
      [ "$kind" != deploy ] || [ "$reviewed" = 1 ] || die "refusing: migrations unknown; check them yourself, then pass --migrations-reviewed"
    else
      added=$(comm -13 <(echo "$mo") <(echo "$mn"))
      removed=$(comm -23 <(echo "$mo") <(echo "$mn"))
      if [ -n "$added" ]; then
        log "the new version adds these migrations (they run while $old still serves):"
        sed 's/^/    /' <<<"$added"
        [ "$kind" != deploy ] || [ "$reviewed" = 1 ] \
          || die "refusing: read these migrations first. Additive ones are fine (pass --migrations-reviewed); destructive ones need a stop-start release"
      fi
      if [ -n "$removed" ]; then
        log "WARNING: the new version lacks migrations the database already has (an older version):"
        sed 's/^/    /' <<<"$removed"
      fi
      [ -n "$added$removed" ] || log "no migration changes"
    fi

    local ao an
    ao=$(fact assets "$fo"); an=$(fact assets "$fn")
    if [ -z "$ao" ] || [ -z "$an" ]; then
      log "WARNING: could not read the frontend files of the images"
      frontend_changed=1
    elif [ "$ao" != "$an" ]; then
      frontend_changed=1
      if [ "$(fact asset-404 "$fo")" = yes ] && [ "$(fact asset-404 "$fn")" = yes ]; then
        log "frontend files differ; both versions answer a missing /assets/ file with 404, the proxy retries the other colour"
      elif [ "$kind" = deploy ] && [ "$force" != 1 ]; then
        die "refusing: the frontend files differ and a version answers a missing /assets/ file with the page instead of 404: pages loading during the switch would break. Pass --force-frontend to accept that"
      else
        log "WARNING: frontend files differ and a version lacks the missing-asset 404: pages loading during the switch may break"
      fi
    else
      log "frontend files identical"
    fi
  fi

  if [ "$dry" = 1 ]; then
    log "dry run: would tag ${new_id:7:12} as $REPO:$new, start $P-$new, wait until it is UP, set $old to DRAIN and stop it"
    dc up --dry-run -d --no-deps "$P-$new" 2>&1 | sed 's/^/    (compose dry run) /' || true
    return 0
  fi

  local prev_id
  prev_id=$(image_id "$REPO:$new")
  if [ -n "$prev_id" ] && [ "$prev_id" != "$new_id" ]; then
    docker tag "$prev_id" "$REPO:prev-${prev_id:7:12}"   # keep the image the idle colour had
  fi
  docker tag "$new_id" "$REPO:$new"
  set_state "$new" ready
  local t0 t1 t2
  t0=$(date +%s)
  log "start $P-$new"
  dc up -d --no-deps "$P-$new"
  if ! wait_ready "$new"; then
    log "$P-$new did not become ready within ${READY_TIMEOUT}s; undoing ($P-$old kept serving)"
    docker logs --tail 200 "$P-$new" 2>&1 | grep -E 'ERROR|FATAL|panic' | tail -5 || true
    dc stop "$P-$new" || true
    [ -z "$prev_id" ] || docker tag "$prev_id" "$REPO:$new"
    die "$kind aborted; nothing changed for users"
  fi
  t1=$(date +%s)
  set_state "$old" drain
  log "$P-$old set to DRAIN: new requests go to $P-$new only"
  if [ "$frontend_changed" = 1 ] && [ -n "$HOOK" ]; then
    log "frontend changed: running SUB2API_AFTER_SWITCH_HOOK"
    OLD_COLOUR=$old NEW_COLOUR=$new sh -c "$HOOK" || log "WARNING: the hook failed (exit $?)"
  fi
  log "stop $P-$old: it finishes its in-flight requests first (up to SUB2API_SHUTDOWN_TIMEOUT_SECONDS)"
  dc stop "$P-$old"
  set_state "$old" ready
  t2=$(date +%s)
  [ "$(proxy_status "$new")" = UP ] || die "$new is not UP in the proxy after the switch; check '$0 status'"
  [ "$(run_state "$P-$old")" = stopped ] || die "$old is still running after the stop; check '$0 status'"
  log "done: $new ${new_id:7:12} serves (ready after $((t1 - t0))s); $old stopped after draining $((t2 - t1))s"
}

# ------------------------------------------------------------------ main
cmd=${1:-status}
shift || true
DRY=0 REVIEWED=0 FORCE=0 ARGS=()
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY=1 ;;
    --migrations-reviewed) REVIEWED=1 ;;
    --force-frontend) FORCE=1 ;;
    -*) die "unknown option $1" ;;
    *) ARGS+=("$1") ;;
  esac
  shift
done

case "$cmd" in
  status) cmd_status ;;
  init | deploy | rollback | restart)
    if command -v flock >/dev/null 2>&1; then
      exec 9>.bluegreen.lock
      flock -n 9 || die "another bluegreen.sh is running"
    fi
    case "$cmd" in
      init) cmd_init "$DRY" ;;
      deploy)
        [ -n "${ARGS[0]:-}" ] || die "deploy needs an image, e.g. weishaw/sub2api:<version>"
        cmd_switch "${ARGS[0]}" deploy "$DRY" "$REVIEWED" "$FORCE"
        ;;
      rollback) cmd_switch @stopped rollback "$DRY" 1 1 ;;
      restart) cmd_switch @current restart "$DRY" 1 1 ;;
    esac
    ;;
  *)
    sed -n '2,/^set -euo pipefail/p' "$0" | sed '$d'
    exit 2
    ;;
esac
