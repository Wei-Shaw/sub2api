# Blue-green deployment (Docker Compose)

Upgrade or restart Sub2API without dropping requests: a small proxy stays in front of two app containers,
**blue** and **green**. One serves; a release starts the other with the new version, moves new requests to
it, and lets the old one finish what it is doing (long streams included) before it stops.

It is optional. Without it nothing changes: the app settings it relies on are off by default.

```
clients / Nginx / CDN ──▶ sub2api (HAProxy, port 8080) ──▶ sub2api-blue  ─┐
                                                       └─▶ sub2api-green ─┴─▶ postgres, redis
```

- `sub2api` takes over the name, port and network of the former app container, so whatever is in front of
  it (a reverse proxy, a CDN, other containers calling `http://sub2api:8080`) needs no change. It is never
  recreated by a release.
- Both colours share the database, Redis and the data volume. Normally exactly one runs.

## Files

| File | Purpose |
|---|---|
| `docker-compose.bluegreen.yml` | Overlay for `docker-compose.yml`: the proxy and the two colours |
| `bluegreen/haproxy.cfg` | Proxy configuration |
| `bluegreen.sh` | `init`, `status`, `deploy`, `rollback`, `restart` |

## Requirements

- Docker Compose 2.24.4 or newer (`docker compose version`).
- A Sub2API version that includes graceful drain and the missing-asset 404 (both added together with this
  deployment). Older versions cannot drain: their in-flight requests would be cut when they stop.
- The same directory layout as `docker-compose.yml` (or `docker-compose.local.yml`, see below), with `.env`.

## Switching over (once)

1. Upgrade to a version that meets the requirement above, the usual way (`docker compose pull && docker
   compose up -d`), and check it runs.
2. Put the three files above next to `docker-compose.yml`, and add to `.env`:

   ```
   COMPOSE_FILE=docker-compose.yml:docker-compose.bluegreen.yml
   ```

   From then on every `docker compose` command in this directory uses both files. Do not pass
   `-f docker-compose.yml` any more: without the overlay, Compose would turn `sub2api` back into the app.
3. Run `./bluegreen.sh init`. It tags the running image as `sub2api-bluegreen:blue`, starts `sub2api-blue`
   next to the running app, and once that is healthy replaces container `sub2api` with the proxy. Requests
   are refused for a few seconds during that replacement, this one time.
4. `./bluegreen.sh status` shows the colours and their state in the proxy.

If you deploy with `docker-compose.local.yml` from a checkout (instead of `docker-deploy.sh`, which saves
it as `docker-compose.yml`), use it in `COMPOSE_FILE` and also set
`SUB2API_BLUEGREEN_BASE=docker-compose.local.yml` in `.env`.

## Releasing

```bash
./bluegreen.sh deploy weishaw/sub2api:<version> --dry-run   # checks only
./bluegreen.sh deploy weishaw/sub2api:<version>
```

1. Pulls the image if needed and tags it as the idle colour (`sub2api-bluegreen:green`, say).
2. Starts that colour and waits until it answers `/health` and the proxy has it UP.
3. Sets the old colour to DRAIN in the proxy: from then on it gets no new requests.
4. Stops the old colour. It answers `/health` with 503 for `SUB2API_DRAIN_SECONDS`, then closes its listener
   and waits up to `SUB2API_SHUTDOWN_TIMEOUT_SECONDS` for in-flight requests and WebSocket sessions.
   The command returns when the old colour has exited.
5. Sets the old colour back to READY, so it can serve again the next time it starts.

If the new colour does not become ready, the script stops it and changes nothing for users.

It refuses to deploy when:

- **The new version adds database migrations.** The new colour runs them on the shared database while the
  old one still serves. Additive migrations (new tables, columns, indexes) are fine: read them in the
  release, then pass `--migrations-reviewed`. Migrations that drop or rename things, or change a column's
  type, break the old version while it drains: release those the classic way (stop, then start).
- **The frontend files differ and one of the versions still answers a missing `/assets/` file with the page
  instead of 404.** While both colours serve (a few seconds), a page from one may ask the other for its
  scripts. With the 404 the proxy retries on the other colour; without it the page breaks, and a CDN or the
  browser may cache the broken answer. `--force-frontend` accepts that risk.

Do not use `docker compose pull` / `docker compose up -d` to upgrade the app any more: the colours run the
local images `sub2api-bluegreen:blue` / `:green`, which only `bluegreen.sh` moves. (`docker compose up -d`
is harmless: it leaves the colours alone.) Likewise, the admin panel's restart button restarts the serving
container in place, with a few seconds of downtime as before; use `./bluegreen.sh restart` instead.

## Rolling back and restarting

```bash
./bluegreen.sh rollback   # start the stopped colour again (the previous version), drain the current one
./bluegreen.sh restart    # switch colours with the running image, e.g. after changing a setting in .env
```

After a `restart` both colours hold the current image; go back further with `deploy <older image>` (the
images a colour held before are kept as `sub2api-bluegreen:prev-<id>`).

## Settings

In `.env`:

| Variable | Default | Meaning |
|---|---|---|
| `SUB2API_DRAIN_SECONDS` | `10` | How long a stopping colour keeps serving with `/health` at 503 |
| `SUB2API_SHUTDOWN_TIMEOUT_SECONDS` | `600` | How long it then waits for in-flight requests |
| `SUB2API_STOP_GRACE_PERIOD` | `11m` | Docker stop timeout; keep it above the two values above plus 10 s |
| `SUB2API_READY_TIMEOUT` | `300` | Seconds `bluegreen.sh` waits for a new colour |
| `SUB2API_AFTER_SWITCH_HOOK` | | Shell command run when the frontend changed, right after the old colour stops getting requests (for example a CDN purge of your HTML pages) |

The app settings behind it (all off by default, see `config.example.yaml`): `server.shutdown_drain_seconds`,
`server.shutdown_timeout_seconds`, `gateway.scheduling.skip_startup_slot_cleanup`.

**Client IP**: the proxy appends the peer address to `X-Forwarded-For`. With the default
`security.trust_forwarded_ip_for_api_key_acl: true` nothing needs to change. If you set it to `false`, add
the proxy's address (the Compose network, e.g. `172.16.0.0/12`) to `server.trusted_proxies`, as you would for
any proxy in front of the app.

**Proxy configuration**: edit `bluegreen/haproxy.cfg`, then reload in place. Do not recreate the container;
that drops every open connection.

```bash
docker exec sub2api haproxy -c -f /usr/local/etc/haproxy/haproxy.cfg && docker kill -s USR2 sub2api
```

## While two colours run

For the seconds to minutes of a switch both versions are up. Things to know:

- Each process keeps some state in memory: short-term account cooldowns, per-session account stickiness,
  image concurrency limits. They are counted separately per colour during the switch.
- Settings are cached for up to about a minute, so the two colours may briefly disagree after a change.
- Periodic jobs coordinate through locks (Redis, some also PostgreSQL), so they do not run twice.
- Avoid admin OAuth authorisation flows during a switch: they keep state in memory.

## Going back to a single container

1. Remove the `COMPOSE_FILE` line from `.env`, and make sure the `sub2api` image in `docker-compose.yml` is
   the version you want.
2. `docker compose up -d sub2api` replaces the proxy with the app (a few seconds of downtime).
3. `docker stop sub2api-blue sub2api-green; docker rm sub2api-blue sub2api-green`
