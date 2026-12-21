# Deployment

> Type: runbook

This page runs amdl in Docker. To install the `amdl` binary and run the backend
without Docker, see [install.md](install.md). To deploy a personal standalone
WebAssembly browser app in one click on Cloudflare Workers (no VPS, NAS, or R2
required), see [workers/web/README.md](../workers/web/README.md).

## Docker

[`deploy/docker-compose.yml`](../deploy/docker-compose.yml) pulls the prebuilt multi-arch
image (`linux/amd64` + `linux/arm64`) from GHCR, so nothing is built locally. Because AMDL
embeds [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) natively in pure Go
(`CGO_ENABLED=0`), a **single unprivileged Alpine container** handles everything — API,
embedded web console, Apple ID + 2FA sign-in, FairPlay decryption, and pure-Go M4A muxing
— with zero external wrapper sidecar, zero QEMU, zero `/dev/kvm`, and zero `ffmpeg`. Copy
`deploy/docker-compose.yml` to an empty directory, create `./data/downloads` first so
Docker does not auto-create it as `root:root` (the entrypoint intentionally never
`chown`s the downloads directory), and start the container:

```bash
mkdir -p data/downloads
docker compose up -d
```

Open `http://localhost:18080/console/`, go to **Account**, and sign in with your Apple ID.
Signed-in accounts, the disk FairPlay key cache, and the optional WebAssembly console bundle
persist under `./data/db/` alongside the SQLite database.

> **WebAssembly console (`/wasm/`):** The container also exposes the desktop-class
> WebAssembly web console at `http://localhost:18080/wasm/` (while the lightweight classic
> console remains available at `/console/`). Until installed, visiting `/wasm/`
> redirects back to `/console/`. Enabling it from the Console banner/Settings (or
> `POST /api/v1/system/wasm/install`) downloads the version-matched
> `amdl-wasm_<version>.tar.gz` and `SHA256SUMS` from GitHub Releases (requires outbound
> HTTPS access to GitHub from the container) and persists the verified bundle under
> `./data/db/wasm/` across restarts and upgrades. The bundle includes the same
> [playback engine](install.md#built-in-playback) as Desktop. Both remote clients
> use [POST `/api/v1/rpc/player`](api.md#player) and stream audio directly from
> Apple’s CDN. The desktop app can connect without installing the WASM bundle.

Image tags follow the release version **without the leading `v`** — stable `v2.x.y`
publishes `2.x.y`, `2.x`, and `latest`; prereleases/RCs such as `v2.x.y-rc.1` publish
only `:2.x.y-rc.1` (and `:2.x.y-rc.1-allinone`) and never move `:latest`. Pin a version
by replacing `:latest` in the compose file with the exact tag (no `v` prefix).

> Anonymous pulls need the GHCR package to be public. This repository's is. If you fork
> and self-host, your first push may create a **private** package, and then
> `docker compose up -d` fails with `unauthorized` / `denied` — flip it to public in your
> repository's Packages settings, or build locally instead.

To build from source, uncomment the `build:` block in `deploy/docker-compose.yml` in a
clone and start Compose from `deploy/`. The build context is the repository root and the
Dockerfile is `deploy/server/Dockerfile`; the configs and data then live under `deploy/`:

```bash
cd deploy && docker compose up -d --build
```

Or without compose:

```bash
docker build -f deploy/server/Dockerfile -t amdl-backend .
docker run -d --name amdl-backend \
  --stop-timeout 120 \
  -p 18080:18080 \
  -v ./configs:/app/configs \
  -v ./data/db:/app/data/db \
  -v ./data/downloads:/app/data/downloads \
  amdl-backend
```

The Dockerfile needs no BuildKit: `docker build` works with the classic builder too, as
on Synology DSM, whose Docker has no buildx, and builds for the host's architecture.
Multi-arch images (`--platform linux/amd64,linux/arm64`) need buildx.

Two build args point the build at mirrors where `proxy.golang.org` or
`dl-cdn.alpinelinux.org` is unreachable; the defaults leave both unchanged:

| Build arg | Default | Meaning |
| --- | --- | --- |
| `GOPROXY` | `https://proxy.golang.org,direct` | Go module proxy for the build stage. `go.sum` pins every module, so `GOSUMDB` needs no change. |
| `ALPINE_MIRROR` | `https://dl-cdn.alpinelinux.org/alpine` | Replaces that URL in the runtime stage's `/etc/apk/repositories` before `apk add`; the mirror stays in the image's file. |

```bash
docker build -f deploy/server/Dockerfile -t amdl-backend \
  --build-arg GOPROXY=https://goproxy.cn,direct \
  --build-arg ALPINE_MIRROR=https://mirrors.tuna.tsinghua.edu.cn/alpine .
```

With compose, uncomment the `args:` under `build:`; `deploy/docker-compose.yml` has them
as a comment.

The image is a multi-stage build: the build stage cross-compiles a static binary
(`CGO_ENABLED=0`, pure-Go SQLite), and the runtime stage is Alpine with
`ca-certificates`, `tzdata` and `su-exec` (no `ffmpeg` required). The container starts the entrypoint as root,
seeds config and gives the backend's own state to `PUID:PGID` (default `1000:1000`), then
drops to that user via `su-exec` to run the backend.

The container health check hits `GET /api/v1/health` on port 18080, the
`server.listen` (`:18080`) the entrypoint passes to `amdl serve`. Overriding `server.listen` to
another port fails the check; publish another host port with the compose
`ports` mapping instead.

<a id="all-in-one-nas-image"></a>

## Single-container NAS deployment (`amd64` & `arm64`)

`deploy/server/Dockerfile` (`ghcr.io/amdl-web/apple-music-downloader:latest` and the
backwards-compatible `:latest-allinone` alias, multi-arch `linux/amd64` + `linux/arm64`)
runs the entire backend and Apple Music protocol/DRM stack natively in pure Go inside a
single lightweight unprivileged **Alpine** container (`CGO_ENABLED=0`, static binary, zero
glibc or kernel feature requirements):

- **Works on every NAS and SBC architecture**: runs identically on `linux/amd64` and
  `linux/arm64` — Synology DSM (including older kernel `4.4.302+` without
  `CONFIG_USER_NS`), Unraid, TrueNAS, Raspberry Pi, and Debian/Ubuntu servers.
- **Zero virtualization or elevated privileges**: no `--privileged`, no `/dev/kvm`, no
  external wrapper container, no QEMU guest, no Linux user namespaces, and no external
  runtime downloads.
- **Unified persistent state**: signed-in Apple Music accounts (`/app/data/db/accounts/`),
  FairPlay disk key cache (`/app/data/db/keys/`), and manual token overrides
  (`/app/data/db/usertoken/`) all persist inside the `./data/db:/app/data/db` mount and
  survive container recreations and image upgrades automatically.
- **Seamless upgrades**: `:latest-allinone` is an alias of `:latest`, and
  [`deploy/docker-compose.allinone.yml`](../deploy/docker-compose.allinone.yml) continues
  to work unchanged for existing NAS installations.

### Worked example: Synology DS923+ (DSM 7.4.1, kernel 4.4.302+)

Verified on a Synology DS923+ (AMD Ryzen Embedded R1600 2C/4T, DSM 7.4.1-90080, kernel
`4.4.302+`, NVMe `/volume3` + HDD `/volume1`; historical NAS comparison in
[Benchmarks](benchmarks.md#6-synology-ds923-weak-cpu-nas-benchmark-all-in-one-native-lite--v22-vs-qemu-kvm--v20)):

1. **Find your DSM user's UID/GID and pre-create directories** (keep config, database,
   account state, key cache, and `tmp` on NVMe `/volume3`; keep finished audio on the HDD
   music share `/volume1`):

   ```bash
   id <your-dsm-user>
   # Example output: uid=1026(user) gid=100(users) groups=100(users),101(administrators)

   mkdir -p /volume3/docker/amdl/configs \
            /volume3/docker/amdl/data/db \
            /volume3/docker/amdl/data/tmp \
            /volume1/music/amdl
   chown -R 1026:100 /volume3/docker/amdl/configs \
                     /volume3/docker/amdl/data
   ```

2. **Create `/volume3/docker/amdl/compose.yaml`**:

   ```yaml
   name: amdl

   services:
     amdl:
       image: ghcr.io/amdl-web/apple-music-downloader:latest
       container_name: amdl
       restart: unless-stopped
       stop_grace_period: 2m
       ports:
         - "0.0.0.0:18080:18080"
       # Preserves Synology's administrators supplementary group (gid 101) for
       # shared-folder ACL write access on /volume1/music.
       user: "1026:100"
       group_add:
         - "101"
       environment:
         TZ: "Asia/Shanghai"
       volumes:
         - ./configs:/app/configs
         - ./data/db:/app/data/db
         - ./data/tmp:/app/data/tmp
         - /volume1/music/amdl:/app/data/downloads
   ```

   On NAS systems without supplementary-group ACLs (Unraid, TrueNAS, plain Linux), omit
   `user:` / `group_add:` and set `PUID` / `PGID` under `environment:` instead.

3. **Start and sign in**:

   ```bash
   cd /volume3/docker/amdl
   docker compose up -d
   ```

   Verify `curl -fsS http://127.0.0.1:18080/api/v1/wrapper/status` reports
   `"ready":true,"login_supported":true`, then open `http://<nas-ip>:18080/console/` →
   **Account** to sign in with your Apple ID (2FA is handled directly in the Console).

4. **Building locally on DSM** (no Buildx required; supports China mirrors):

   ```bash
   docker build -f deploy/server/Dockerfile \
     --build-arg GOPROXY=https://goproxy.cn,direct \
     --build-arg ALPINE_MIRROR=https://mirrors.tuna.tsinghua.edu.cn/alpine \
     -t amdl-backend .
   ```

5. **Upgrading**: pull the new `:latest` (or `:latest-allinone`) tag and run
   `docker compose up -d`. Signed-in sessions under `/volume3/docker/amdl/data/db/accounts/`
   and cached FairPlay keys under `data/db/keys/` survive upgrades automatically.

## Stopping and restarting

`docker compose stop`, `restart` and `up -d` after an image update are safe while jobs
run. On SIGTERM the backend stops taking requests, ends open event streams, and stops
its workers without cancelling their jobs: those stay `running` in the database and
resume on the next start (`job_recovered`), skipping tracks whose files are already there.
Partial transfers resume too while the container's `data/tmp` survives (a restart keeps
it; recreating the container starts those tracks over). Each shutdown step is bounded,
about 105 s in the worst case, so the container needs more than Docker's default 10 s:
`deploy/docker-compose.yml` sets `stop_grace_period: 2m`, and `docker run` needs
`--stop-timeout 120`. With less, Docker kills the process before it closes the database.
The order of the steps is in [Architecture](architecture.md#1-process-and-lifecycle).

After a hand edit of `config.yaml`, `POST /api/v1/config/reload` (the console's "Reload
from file") applies its runtime keys and logging level; an invalid file is reported and
the running config stays.

## Behind a reverse proxy

The service has no authentication of its own; put access control in the proxy in front
of it. Its event streams (`/api/v1/downloads/events`, `/api/v1/downloads/{id}/events`,
`/api/v1/logs/stream`) are Server-Sent Events and send `X-Accel-Buffering: no`, which
nginx honors; for other proxies, or an nginx that ignores the header
(`proxy_ignore_headers`), turn response buffering off for those paths
(`proxy_buffering off;` in nginx), and allow a read timeout above the 15 s keepalive
interval.

## Catalog proxy (Cloudflare WARP)

When deploying on cloud or VPS providers (AWS, DigitalOcean, Hetzner, Vultr, etc.), Apple's
catalog endpoint (`amp-api.music.apple.com`) frequently returns `503 Service Unavailable` or
rate-limits datacenter IP ranges. Rather than setting a process-wide `HTTPS_PROXY` (which
would also push large lossless audio CDN transfers through the proxy and bypass
`download.media_cdn_ip`), set `catalog.proxy` ([Configuration](configuration.md#catalog-tokens-and-the-hi-res-manifest))
to route only catalog and metadata requests through a local SOCKS5/HTTP proxy such as
Cloudflare WARP.

> **Public VPS security**: `amdl` has no built-in authentication, and Docker's default
> `ports: ["18080:18080"]` binds `0.0.0.0` (bypassing UFW on Linux). On a public VPS, change
> the Compose port mapping to `"127.0.0.1:18080:18080"` and reach the Console through an
> authenticated reverse proxy ([Behind a reverse proxy](#behind-a-reverse-proxy)) or an SSH
> tunnel (`ssh -L 18080:127.0.0.1:18080 user@your-vps`).

### Option 1: Docker Compose WARP sidecar (`--profile warp`)

Both [`deploy/docker-compose.yml`](../deploy/docker-compose.yml) and
[`deploy/docker-compose.allinone.yml`](../deploy/docker-compose.allinone.yml) run the
single pure-Go multi-arch `amdl` container (`linux/amd64` + `linux/arm64`) with an
optional `warp` sidecar (`caomingjun/warp`, `linux/amd64` + `linux/arm64`) under the
`warp` profile. It persists registration under `./data/warp`, exposes SOCKS5 and HTTP
internally on `warp:1080`, and never publishes port `1080` on the host:

```bash
docker compose --profile warp up -d
docker compose --profile warp ps
```

1. Wait ~15 s until `amdl-warp` reports `healthy` in `ps` (on a slow 1 vCPU VPS, raise
   `WARP_SLEEP` to `"10"`).
2. Open the Console (`http://127.0.0.1:18080/console/` via your reverse proxy or SSH tunnel),
   go to **Settings › Jobs › Catalog proxy**, and enter `socks5://warp:1080`.
3. Click **Test** to probe `amp-api.music.apple.com` through WARP (it checks the draft value
   without saving). Once it reports latency and `amp-api.music.apple.com`, click **Save** at
   the bottom — `catalog.proxy` applies immediately with no restart.

Host notes for `caomingjun/warp`:
- The `amdl` container itself stays unprivileged; only the optional `warp` sidecar
  requires `NET_ADMIN` and `/dev/net/tun`. On restricted hosts without `/dev/net/tun`
  (some OpenVZ/unprivileged LXC containers or locked-down NAS boxes), skip `--profile
  warp` and point `catalog.proxy` at any reachable external SOCKS5/HTTP proxy.
- If the host kernel disables IPv6 (`ipv6.disable=1`), remove the
  `net.ipv6.conf.all.disable_ipv6=0` line under `warp.sysctls`.

### Option 2: Bare-metal Linux VPS (`cloudflare-warp` in proxy mode)

Official `warp-cli` proxy mode listens **only on `127.0.0.1:40000`**. Use this option when
running `amdl` directly on the host (`amdl serve` or `amdl service install`). Default
bridge-mode Docker containers cannot reach the host's loopback `127.0.0.1:40000` — use
[Option 1](#option-1-docker-compose-warp-sidecar---profile-warp) for Docker instead.

1. **Install `cloudflare-warp`** on Debian/Ubuntu (see `https://pkg.cloudflareclient.com/`
   for other distributions) and start its daemon:

   ```bash
   curl -fsSL https://pkg.cloudflareclient.com/pubkey.gpg | sudo gpg --yes --dearmor --output /usr/share/keyrings/cloudflare-warp-archive-keyring.gpg
   echo "deb [signed-by=/usr/share/keyrings/cloudflare-warp-archive-keyring.gpg] https://pkg.cloudflareclient.com/ $(lsb_release -cs) main" | sudo tee /etc/apt/sources.list.d/cloudflare-client.list
   sudo apt-get update && sudo apt-get install -y cloudflare-warp
   sudo systemctl enable --now warp-svc
   ```

2. **Register and switch to local SOCKS5 proxy mode** (keeps your VPS routing and SSH untouched):

   ```bash
   warp-cli --accept-tos registration new
   warp-cli mode proxy
   warp-cli proxy port 40000
   warp-cli connect
   warp-cli status   # wait until "Status update: Connected"
   ```

3. **Verify WARP is active** (`warp=on` or `warp=plus`):

   ```bash
   curl --socks5-hostname 127.0.0.1:40000 https://cloudflare.com/cdn-cgi/trace
   ```

4. **Point `amdl` at the local proxy** (pick any one):
   - **CLI (fastest on a headless VPS, applies immediately without restart)**:

     ```bash
     amdl config set catalog.proxy=socks5://127.0.0.1:40000
     ```

   - **Web Console**: `amdl serve` listens on `127.0.0.1:18080` by default (`amdl service
     status` prints the loopback port when installed as a service). Forward it over SSH
     (`ssh -L 18080:127.0.0.1:<port> user@your-vps`) or serve it behind an authenticated
     reverse proxy, open **Settings › Jobs › Catalog proxy**, enter
     `socks5://127.0.0.1:40000`, click **Test**, then click **Save**.
   - **Manual `config.yaml` edit**: set `catalog.proxy: "socks5://127.0.0.1:40000"` in
     `./configs/config.yaml` (`amdl serve`) or `~/.config/AMDL/server/config.yaml`
     (`amdl service install`), then apply it with `amdl config reload`.

   You can also trigger the backend's own Apple API probe from the shell (replace `18080`
   with your server port):

   ```bash
   curl -fsS -X POST http://127.0.0.1:18080/api/v1/config/test-network \
     -H 'Content-Type: application/json' \
     -d '{"target":"catalog_proxy","value":"socks5://127.0.0.1:40000"}'
   ```

### Scope boundary

`catalog.proxy` covers every Apple control-plane HTTP request sent by the `amdl` backend:
web-token scraping (`music.apple.com`), catalog lookups, search, animated covers, personal
library sync, cover artwork, lyrics, and the in-process native engine's
`play/buy/init.itunes.apple.com` requests (Apple ID + 2FA sign-in, Hi-Res
`subPlaybackDispatch` manifests, FairPlay `/music/fps` key delivery, and
`media-user-token` exchange). Media CDN audio downloads
(`aod/audio/mvod.itunes.apple.com`) remain direct for full throughput.

## Config storage and seeding

Runtime configuration and webhooks live inside **SQLite (`/app/data/db/amdl.db`)**, so
settings changed in the Console or API survive container rebuilds without any `config.yaml`
on disk. When `/app/configs` is writable, the entrypoint copies the current image's
`config.example.yaml` and `hooks.example.yaml` into `/app/configs` for reference (and skips
copying gracefully when `/app/configs` is mounted read-only `:ro`).

- `config.yaml` is **optional**: drop a partial `config.yaml` into `./configs` (or pass
  `AMDL_<SECTION>_<KEY>` env vars) only when you want to override and lock specific keys.
  Existing legacy `config.yaml` and `hooks.yaml` files from earlier releases are migrated
  automatically into `amdl.db` on first start and archived as `.migrated`
  ([configuration.md](configuration.md#upgrading-from-yaml-only-installs-and-rollback)).
  Retired keys (`wrapper.data_dir`, `wrapper.login_timeout_seconds`, `tools.ffmpeg`, etc.)
  left in an older `config.yaml` are dropped with a startup warning; `wrapper.address`,
  `wrapper.token`, and `wrapper.timeout_seconds` remain active for optional remote wrapper
  routing.
- Because a container must not listen on loopback, the entrypoint passes
  `--init server.listen=:18080` to `amdl serve`, which defaults to `:18080` and overrides a
  loopback `server.listen` left in an older `config.yaml` with a startup warning.
- Optional library migration tools (**Faststart M4A layout** and **ALAC to FLAC conversion**)
  are available directly in the embedded Web Console under **Settings → Migrations** as well as
  inside the container via CLI (for example
  `docker exec amdl-backend /app/amdl --server http://127.0.0.1:18080 migrate scan alac-to-flac-v1 --scope db --wait`).

## Environment variables

Every configuration key can be overridden and locked via `AMDL_<SECTION>_<KEY>` (for
example `AMDL_CATALOG_PROXY`, `AMDL_DOWNLOAD_DOWNLOADS_DIR`, `AMDL_SERVER_LISTEN`; see
[configuration.md](configuration.md#environment-variables-and-first-values)). Unrecognized
`AMDL_*` variables emit a startup warning. Container variables:

| Variable | Default | Meaning |
| --- | --- | --- |
| `PUID` | `1000` | UID the backend runs as. Applied on every start, when the entrypoint gives the backend's own state to `PUID:PGID` (see [Ownership](#ownership)); the downloads directory is never re-owned. |
| `PGID` | `1000` | GID the backend runs as. Same behaviour as `PUID`. |
| `TZ` | UTC | Container timezone (IANA name, e.g. `Asia/Shanghai`). Affects log timestamps and the local time exec hooks see. `tzdata` is in the image. |
| `AMDL_CONFIG` | `/app/configs/config.yaml` | Optional partial `config.yaml` override path. |
| `AMDL_HOOKS_CONFIG` | `/app/configs/hooks.yaml` | Optional `hooks.yaml` path for `exec` hooks. |

Three ways to change configuration: the console's Settings page (`PUT /api/v1/config`),
which persists directly to `amdl.db` (every key except `server.listen` and `database.path`;
restart keys apply after `POST /api/v1/system/restart`, in place, no container restart);
`AMDL_<SECTION>_<KEY>` environment variables; or an optional partial `config.yaml` in the
mounted directory — runtime keys apply on `POST /api/v1/config/reload` (see
[Stopping and restarting](#stopping-and-restarting)), and keys set in `config.yaml` or env
are locked in Settings until removed. Keep `database.path` at its default and move the data
with the volume mapping: the entrypoint gives only the default path to `PUID:PGID`.

To avoid running as root at all, use `docker run --user <uid>:<gid>` (or compose's
`user:`). The entrypoint then skips the privilege drop and the ownership fixes, ignores
`PUID`/`PGID`, and you are responsible for making the mounts writable by that user; the
image's own directories, `data/tmp` included, already are (see [Mounts](#mounts)).

### Shares granted through a group (Synology)

`PUID`/`PGID` mode runs the backend with exactly one group, `PGID`: `su-exec` drops every
supplementary group, and Compose's `group_add` has no effect there. On a share whose
write access comes through a supplementary group, such as Synology DSM's
`administrators` (gid 101), run the container as that user instead, with the extra group
added:

```yaml
services:
  amdl-backend:
    user: "1026:100"   # the DSM user's uid and its primary gid (users)
    group_add:
      - "101"          # administrators, which grants write on the share
```

Check the ids with `id <user>` on the NAS. This shape ran on a Synology DS923+ (DSM 7.3.2).
The mounts still need write access for that uid or one of its groups.

## Mounts

`deploy/docker-compose.yml` bind-mounts three directories:

| Host | Container | Contents |
| --- | --- | --- |
| `./configs` | `/app/configs` | `config.yaml`, `config.example.yaml`, `hooks.yaml` |
| `./data/db` | `/app/data/db` | SQLite database (`database.path`, default `data/db/amdl.db`), native Apple Music account state (`accounts/`), FairPlay key cache (`keys/`), and manual token overrides (`usertoken/`) |
| `./data/downloads` | `/app/data/downloads` | Finished files. Change the host side to put them elsewhere, e.g. `/path/to/music:/app/data/downloads` |

`data/tmp` stays inside the container and needs no mount, whatever uid the backend runs
as: the image creates `/app/configs` and `/app/data` with its `db`, `tmp` and `downloads`
directories world-writable with the sticky bit, like `/tmp`, so a `user:` uid can write
to any of them that is not mounted. A mount brings the host directory's own permissions
instead. `data/tmp` is the staging area for the
download, decrypt, remux, verify and tag steps (see `download.temp_dir` in
[`configs/config.example.yaml`](../configs/config.example.yaml)). If your storage driver
is slow, mount it separately onto a fast host disk, kept apart from `data/downloads`.

Logs go to stdout (`docker logs amdl-backend`) and to the in-memory buffer the console's
Logs page reads; the backend writes no log file, so there is no log mount.

### Ownership

Set `PUID`/`PGID` to the uid/gid that owns the host directories. Started as root, the
entrypoint gives only the backend's own state to `PUID:PGID`, and only entries whose owner
differs:

- the config directory itself, `config.yaml`, `config.example.yaml` and `hooks.yaml`;
- `/app/data` itself;
- the database directory and its files (`amdl.db`, `-wal`, `-shm`, `-journal`), at
  the default `data/db/amdl.db`, plus its `accounts/`, `keys/`, and `usertoken/`
  subdirectories;
- `/app/data/tmp` and everything in it, without crossing into another mount.

It never touches `/app/data/downloads`, which is usually a music library. That directory
must already be writable by `PUID:PGID`: create the host directory before the first start
(Docker creates a missing bind-mount source as root) and give it to that uid/gid, for
example `mkdir -p data/downloads && chown 1000:1000 data/downloads`. The entrypoint logs a
warning at start when it is not writable. A `database.path` or `download.temp_dir` set
only in `config.yaml` to another place is not re-owned either.

To check the entrypoint after changing it, start the container as root with a `PUID` that
differs from the owner of a bind-mounted downloads directory holding a file, then compare
`stat -c '%u:%g'` of that directory and file before and after: neither may change, while
`/app/data/tmp` and the database files now belong to `PUID:PGID`.

<a id="the-wrapper"></a>

## Native Apple Music engine (no external wrapper)

AMDL embeds [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) directly inside the
backend binary (`CGO_ENABLED=0`) on both `linux/amd64` and `linux/arm64`. No external
wrapper container, sidecar, QEMU VM, `/dev/kvm`, or Linux user namespaces are needed:

- **Sign in directly in the Console or CLI**: Open `http://<host>:18080/console/` →
  **Account** (or run `amdl wrapper login`) to sign in with your Apple ID and 2FA code.
  Verify readiness with `GET /api/v1/wrapper/status` (`ready: true`,
  `login_supported: true`) and list accounts with `GET /api/v1/accounts`.
- **Up to 10 accounts in one container**: Each account serves its own storefront, with
  independent `library_sync` and `apple_library` switches, subscription checks
  (`GET /api/v1/accounts/{account_id}/subscription`), and remote 10-device slot management
  (`GET`/`DELETE /api/v1/accounts/{account_id}/devices`).
- **Automatic `media-user-token` management**: Each signed-in account's `media-user-token`
  is exchanged and refreshed natively in-process (`session.json`), so radio stations,
  lyrics, private playlist covers, library sync, and the Apple library cache work out of
  the box ([configuration.md](configuration.md#the-media-user-token)).
- **Persistent state**: Account credentials (`accounts/`, mode `0700`/`0600`) and the disk
  FairPlay key cache (`keys/`) live inside `/app/data/db/` (your `./data/db` mount) and
  survive container upgrades automatically. Keep the AMDL API port off untrusted networks,
  or place an authenticated reverse proxy in front of it
  ([Behind a reverse proxy](#behind-a-reverse-proxy)).

## Releases

Releases are cut from `main` by running the `Release` workflow manually
(`workflow_dispatch`) with an explicit version (e.g. `v2.2.0` or `v2.2.0-rc.3`):

- **Stable releases** reuse completed full push CI on the exact commit on
  `main`, or call the same full CI workflow alongside packaging (including
  after light-only changes or with `run_gates=true`). Full push CI includes
  native Windows tests. Failed, cancelled or unverifiable CI stops the
  release before packaging. A final check after
  draft uploads blocks publication for failed, cancelled, unknown or still
  pending push CI. Resolve the underlying CI failure and retry the release
  with the same version and SHA to reuse a matching draft. Stable releases
  always run CLI cross-builds and full
  6-platform desktop packaging from the selected commit, verify all binaries,
  installers, and signed update manifests on a draft release before publishing
  atomically, and then cascade into `Docker Publish`.
- **Prereleases / RCs** dispatch directly from `main` with no prep PR needed:
  by default (`run_gates=auto`, `publish_docker=auto`, `full_desktop_matrix=auto`),
  they use the stable CI policy. Only an explicit `run_gates=false` permits
  fast-tracking light, missing or pending push CI; it does not override failures.
  RCs publish a versioned Docker image by default without moving `latest`
  or the major.minor tag. Set `publish_docker=false` to skip the image.
  RCs skip desktop delta patch generation (`updates.deltas = 0` in
  `apps/desktop/mygo.config.ts`) and narrow desktop packaging to
  `linux/amd64`, `windows/amd64`, and `darwin/arm64` (opt in to the full
  6-platform desktop matrix with `full_desktop_matrix=true`; full signed update
  archives and `update-<os>-<arch>.json` manifests for the built targets are still
  attached, and stable releases always use the full 6-platform desktop matrix).

Pushing a tag does not trigger a release.

Release notes are rendered in one pass by `.github/scripts/render-release-notes.mjs`,
reading curated bilingual (English + Simplified Chinese) notes from the repository
first:

```text
.github/release-notes/<version>.md
```

`v2.2.0-rc.1` uses `.github/release-notes/v2.2.0-rc.1.md`. When that file is
missing or empty, the workflow uses an optional `notes` dispatch input or falls
back to generating a changelog from commits via
`.github/scripts/generate-changelog.js`. In every case,
`render-release-notes.mjs` injects cleanly separated English and Simplified Chinese packages & install sections (inside `## English` / `## 简体中文` for curated bilingual notes, or at the bottom otherwise, omitting the Docker image row when `publish_docker` is disabled).

`Docker Publish` packages the release's linux/amd64 and linux/arm64 CLI binaries
using `deploy/server/Dockerfile.prebuilt`. Standalone runs build from source
using `deploy/server/Dockerfile`. Stable releases push to
`ghcr.io/amdl-web/apple-music-downloader` with tags `{version}`, `{major}.{minor}`
and, conditionally, `latest` — plus the backwards-compatible `{version}-allinone`,
`{major}.{minor}-allinone`, and `latest-allinone` aliases pointing to the same pure-Go
multi-arch image. It can also be dispatched manually against an existing tag
to re-issue an image; manual runs do **not** move `latest` unless you tick the option, so
re-publishing an old version cannot drag `latest` backwards. Releases published by hand
from the GitHub UI trigger it too, and prereleases never move `latest`.
