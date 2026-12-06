# Deployment

> Type: runbook

This page runs amdl in Docker. To install the `amdl` binary and run the backend
without Docker, see [install.md](install.md).

## Docker

[`deploy/docker-compose.yml`](../deploy/docker-compose.yml) pulls the prebuilt multi-arch
image (linux/amd64 + linux/arm64) from GHCR, so nothing is built locally. Copy it to an
empty directory and start it there:

```bash
docker compose up -d
```

Image tags follow the release version — `v1.2.3` publishes `1.2.3`, `1.2` and `latest`.
Pin a version by replacing `:latest` in the compose file with a concrete tag.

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
  --add-host host.docker.internal:host-gateway \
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
`server.listen` the entrypoint creates `config.yaml` with. A `server.listen` edited to
another port in the file fails the check; publish another host port with the compose
`ports` mapping instead.

## All-in-one NAS image

The default multi-arch image (`deploy/server/Dockerfile`) uses `alpine:3.24` (musl) and
pairs with an external wrapper service. On **x86_64 NAS appliances and older Linux hosts**
— such as Synology DSM 7.x (kernel `4.4.302+` without `CONFIG_USER_NS`, host `glibc 2.36`
older than `native-lite`'s `GLIBC_2.38` build baseline) — running an external wrapper
previously forced either `--privileged` `chroot` or a QEMU KVM virtual machine with
`/dev/kvm` and a `data.img` disk image.

`deploy/server/Dockerfile.allinone` (`ghcr.io/amdl-web/apple-music-downloader:latest-allinone`,
`linux/amd64`) eliminates that second container by bundling `amdl` and the pinned
`native-lite` runtime inside a single unprivileged **Ubuntu 24.04** container (`glibc 2.39`,
`libcurl4t64`, `gosu`):

- **Zero virtualization or elevated privileges**: no `--privileged`, no `/dev/kvm`, no
  QEMU guest, no Linux user namespaces, and no VMM boot-order race scripts.
- **Offline first start & safe upgrades**: `native-runtime-linux-amd64.zip` is baked into
  `/opt/amdl/` and imported automatically into `/app/data/wrapper` on first boot (or
  whenever an image upgrade ships a newer runtime), while signed-in accounts under
  `/app/data/wrapper/native-lite/` and the managed loopback port persist untouched.
- **Same managed-wrapper lifecycle as desktop/service**: `amdl serve --wrapper-dir
  /app/data/wrapper --wrapper-bundle /opt/amdl/native-runtime-linux-amd64.zip` supervises
  `native-lite` in-process via `NativeHub` (automatic crash recovery, `512 MiB` default
  Linux RSS soft-recycle, and Console Account page 2FA login). `wrapper.address` is pinned
  to the managed loopback hub automatically, even if you migrate an existing `config.yaml`
  that previously pointed at `http://wrapper-manager:8080`.
- **When to stick with the two-container setup**: use the default Alpine image plus an
  external wrapper when running on `linux/arm64` (no native Linux arm64 loader) or when
  multiple clients across your LAN share one wrapper session.

### Worked example: Synology DS923+ (DSM 7.4.1, kernel 4.4.302+)

Verified on a Synology DS923+ (AMD Ryzen Embedded R1600 2C/4T, DSM 7.4.1-90080, kernel
`4.4.302+`, NVMe `/volume3` + HDD `/volume1`; see [Benchmarks](benchmarks.md#6-synology-ds923-weak-cpu-nas-benchmark-all-in-one-native-lite--v22-vs-qemu-kvm--v20)):

1. **Find your DSM user's UID/GID and pre-create directories** (keep metadata, wrapper
   state, and `tmp` on NVMe `/volume3`; keep finished audio on the HDD music share
   `/volume1`):

   ```bash
   id <your-dsm-user>
   # Example output: uid=1026(user) gid=100(users) groups=100(users),101(administrators)

   mkdir -p /volume3/docker/amdl/configs \
            /volume3/docker/amdl/data/db \
            /volume3/docker/amdl/data/wrapper \
            /volume3/docker/amdl/data/tmp \
            /volume1/music/amdl
   chown -R 1026:100 /volume3/docker/amdl/configs \
                     /volume3/docker/amdl/data
   ```

2. **Create `/volume3/docker/amdl/compose.yaml`** (adapted from
   [`deploy/docker-compose.allinone.yml`](../deploy/docker-compose.allinone.yml)):

   ```yaml
   name: amdl

   services:
     amdl:
       image: ghcr.io/amdl-web/apple-music-downloader:latest-allinone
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
         - ./data/wrapper:/app/data/wrapper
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

   Wait ~10 s, verify `curl -fsS http://127.0.0.1:18080/api/v1/wrapper/status` reports
   `"managed":{"mode":"serving",...}`, then open `http://<nas-ip>:18080/console/` →
   **Account** to sign in with your Apple ID (2FA is handled directly in the Console).

4. **Building locally on DSM** (no Buildx required; supports China mirrors):

   ```bash
   docker build -f deploy/server/Dockerfile.allinone \
     --build-arg GOPROXY=https://goproxy.cn,direct \
     --build-arg ALPINE_MIRROR=https://mirrors.tuna.tsinghua.edu.cn/alpine \
     --build-arg APT_MIRROR=mirrors.tuna.tsinghua.edu.cn \
     -t amdl-allinone .
   ```

   Optional `NATIVE_LITE_URL` overrides the GitHub download URL for
   `native-runtime-linux-amd64.zip` while still enforcing `NATIVE_LITE_SHA256`.

5. **Upgrading**: pull the new `:latest-allinone` tag and run `docker compose up -d`.
   Signed-in sessions in `/volume3/docker/amdl/data/wrapper/native-lite/` survive
   upgrades automatically; the new image unpacks its bundled `native-lite` runtime and
   prunes the previous `assets/` directory.

## Stopping and restarting

`docker compose stop`, `restart` and `up -d` after an image update are safe while jobs
run. On SIGTERM the backend stops taking requests, ends open event streams, and stops
its workers without cancelling their jobs: those stay `running` in the database and
resume on the next start (`job_recovered`), skipping tracks whose files are already there.
A run that starts while the wrapper does not answer yet, or is not ready, waits for it
(`internal/media#Downloader.awaitWrapper`, about two minutes at most) before it fails.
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

Pick the Compose file that matches your VPS:

- **`linux/amd64` VPS (recommended)**: use [`deploy/docker-compose.allinone.yml`](../deploy/docker-compose.allinone.yml).
  It bundles `amdl` and the `native-lite` wrapper in one unprivileged container — no separate
  wrapper container to build or configure.
- **`linux/arm64` VPS or external wrapper**: use [`deploy/docker-compose.yml`](../deploy/docker-compose.yml)
  and also uncomment `wrapper-manager` (or point `wrapper.address` at an existing wrapper),
  otherwise real downloads have no wrapper session.

Both Compose files include an optional `warp` sidecar (`caomingjun/warp`, `linux/amd64` +
`linux/arm64`) under the `warp` profile. It persists registration under `./data/warp`,
exposes SOCKS5 and HTTP internally on `warp:1080`, and never publishes port `1080` on the host:

```bash
# Recommended on linux/amd64 VPS (all-in-one with built-in wrapper):
docker compose -f docker-compose.allinone.yml --profile warp up -d
docker compose -f docker-compose.allinone.yml --profile warp ps

# Or with the standard Compose file (remember to configure a wrapper too):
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
- The `amdl` container itself stays unprivileged in `docker-compose.allinone.yml`; only the
  optional `warp` sidecar requires `NET_ADMIN` and `/dev/net/tun`. On restricted hosts
  without `/dev/net/tun` (some OpenVZ/unprivileged LXC containers or locked-down NAS boxes),
  skip `--profile warp` and point `catalog.proxy` at any reachable external SOCKS5/HTTP proxy.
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

`catalog.proxy` covers every Apple request sent by the `amdl` backend itself (web-token
scraping, catalog lookups, search, animated covers, personal library sync, cover artwork, and
in-process lyrics / WebPlayback / license requests when a `media-user-token` is available).
Media CDN audio downloads (`aod/audio/mvod.itunes.apple.com`) remain direct for full
throughput. Outbound Apple requests initiated by the wrapper itself (2FA sign-in, `/key`, and
Hi-Res `/m3u8` manifests) are separate from `catalog.proxy`.

## Config seeding

The entrypoint syncs the image's bundled examples into `/app/configs`:

- `config.example.yaml` — copied from the current image on **every** start, so the field
  documentation tracks the version you are running. The backend's bootstrap requires it
  next to `config.yaml`.
- `hooks.yaml` — a fully commented template, copied only when the file is missing, and
  never overwritten.

`config.yaml` is generated by the backend on first start and never touched by the
entrypoint, so what `PUT /api/v1/config` writes survives a container rebuild.

Two repository defaults are unusable inside a container, so the entrypoint passes
container values to `amdl serve --init`, which writes them when it creates `config.yaml`:
`server.listen` `:18080` (a container must not listen on loopback) and `wrapper.address`
`http://host.docker.internal:12340`. After that the file is the one source; change the
wrapper address in the console's Settings. An existing `config.yaml` whose `server.listen`
is on loopback, as an install from before 2.0 kept it while an environment variable set
the real address, is rewritten to `:18080` on every start with a warning in the log.

## Environment variables

No environment variable sets a key (see
[configuration.md](configuration.md#environment-variables-and-first-values)): every
setting is in `config.yaml`, and any other `AMDL_*` variable, the `AMDL_SERVER_LISTEN` and
`AMDL_WRAPPER_ADDRESS` of earlier releases included, is ignored with a startup warning.
Container variables:

| Variable | Default | Meaning |
| --- | --- | --- |
| `PUID` | `1000` | UID the backend runs as. Applied on every start, when the entrypoint gives the backend's own state to `PUID:PGID` (see [Ownership](#ownership)); the downloads directory is never re-owned. |
| `PGID` | `1000` | GID the backend runs as. Same behaviour as `PUID`. |
| `TZ` | UTC | Container timezone (IANA name, e.g. `Asia/Shanghai`). Affects log timestamps and the local time exec hooks see. `tzdata` is in the image. |
| `AMDL_CONFIG` | `/app/configs/config.yaml` | Config file path (native backend support). |
| `AMDL_HOOKS_CONFIG` | `/app/configs/hooks.yaml` | Hooks file path (native backend support). |

Two ways to change configuration: the console's Settings page (`PUT /api/v1/config`),
which changes every key except `server.listen`, `database.path` and `tools.ffmpeg`; restart
keys, such as the wrapper address and the pool sizes, apply after the restart its notice
offers (`POST /api/v1/system/restart`, in place, no container restart). Or edit
`config.yaml` in the mounted directory — runtime keys apply on
`POST /api/v1/config/reload` (see [Stopping and restarting](#stopping-and-restarting)),
the others on a restart. Keep `database.path` at its default and move the data with the
volume mapping: the entrypoint gives only the default path to `PUID:PGID`. Remember that a
`PUT` rewrites the whole file and drops comments.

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
| `./data/db` | `/app/data/db` | SQLite database (`database.path`, default `data/db/amdl.db`) |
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
  the default `data/db/amdl.db`;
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

## The wrapper

Real downloads need a wrapper: the HTTP service that holds the Apple Music account
session and serves device manifests, lyrics, web playback and Widevine licenses, plus a
decryption template per key that the backend runs in-process. Upstream publishes no
container image for either option below, so the compose file builds them from their
repositories. Neither the backend nor the console needs the wrapper to start; verify the
connection with `GET /api/v1/wrapper/status`.

| Option | Upstream | Port | Login |
| --- | --- | --- | --- |
| wrapper-manager v2 (recommended) | [AMDL-Web's wrapper-manager, `manager/` in AMDL-Web/wrapper](https://github.com/AMDL-Web/wrapper/tree/amdl/manager): supervises one wrapper-lite per account behind one HTTP port, at most 10 accounts | 8080 | From the console's Account page, through its `POST /login` |
| wrapper-lite | [AMDL-Web's wrapper fork, `amdl` branch](https://github.com/AMDL-Web/wrapper/tree/amdl): one account | 12340 | On its own command line (`--login user:pass`, with `--code-from-file` for 2FA); the console shows that command |

The local managed guest runs wrapper-manager too. Wrapper-manager holds up to 10 accounts, and amdl serves them all: each account's
storefront is served by its own account, and the console's Settings page switches library
sync and the Apple library per account. A bare wrapper-lite holds one. A wrapper-manager
behind a gateway that checks a key (a Cloudflare Worker, or a reverse proxy) takes the same key on both
sides: make one with `amdl wrapper keygen` (or Generate in the desktop app), set it on the gateway, and
run `amdl config set wrapper.token=<key>` ([configuration.md](configuration.md#wrapper)). Bind a custom
domain to a Worker: mainland China blocks `workers.dev`.

The wrapper-lite that amdl points to is AMDL-Web's fork of
[upstream's `lite` branch](https://github.com/WorldObservationLog/wrapper/tree/lite),
on the fork's `amdl` branch. Upstream builds older than the fork's fixes, which
upstream merged (WorldObservationLog/wrapper#78 and #79), keep the FairPlay decrypt
context of every `/key`; after 1024 of them in one process every `/key` fails
(`KDCanProcessCKC status: -42786` in the wrapper's log, `wrapper /key: code 500` in
amdl's) until the wrapper restarts. Current upstream frees each context once its
template is copied and fetches the persistent key once per `/key` instead of twice,
which halves the time a `/key` takes. The fork adds `GET /token`, which returns the
account's music token: whoever reaches the wrapper's port can read it. It also
records the Apple ID an account logged in with for `/status` and refreshes a stale
token a few seconds after it starts. The managed wrapper and both compose wrapper
services run the fork.

wrapper-manager is AMDL-Web's MIT re-implementation of
[upstream's `v2` branch](https://github.com/WorldObservationLog/wrapper-manager/tree/v2),
written from a description of its behavior without its code. It serves the same API,
forwards the fork's `GET /token`, and installs the wrapper-lite release asset it pins
(`lite-<commit12>` of the fork), checked against its sha256. It records where its
installed payload came from and, on start, replaces one from any other source, such
as upstream's wrapper-manager or an earlier build, keeping the accounts; an existing
`wrapper-data` volume or QEMU `data.img` switches on the first start of a new build.
If that download fails, it keeps the old payload and tries again on the next start; a
download whose sha256 differs stops the manager. Neither upstream nor the fork builds
a native arm64 wrapper-lite, so on arm64 wrapper-manager runs only as its QEMU
variant.

Run natively or in upstream's Docker image, both use `wrapper-lite-rootless`, which needs
user namespaces and `chroot` on a Linux host: `unshare -Ur true` must
succeed there. Docker blocks them by default, so the wrapper-manager service runs
`privileged: true` (upstream's compose) and the wrapper-lite service
`security_opt: seccomp:unconfined` (upstream's compose); a seccomp profile that allows
`unshare` is the alternative.

A host without user namespaces, such as Synology DSM, cannot run that launcher. For most
x86_64 NAS deployments, prefer the single-container
[all-in-one `-allinone` image](#all-in-one-nas-image) above — it
runs `native-lite` directly without `/dev/kvm` or QEMU. If you specifically need a
standalone external wrapper service on DSM (for example to share sessions across multiple
clients on `arm64` or LAN hosts), run wrapper-manager v2's QEMU variant instead (the fork's section
["Run on any OS via QEMU (wrapper-manager-qemu)"](https://github.com/AMDL-Web/wrapper/tree/amdl/manager#run-on-any-os-via-qemu-wrapper-manager-qemu)),
which runs the manager inside a QEMU guest with its own kernel and needs `/dev/kvm`:

- The container needs access to `/dev/kvm` and nothing else: no `privileged` and no added
  capabilities.
- On DSM, `/dev/kvm` exists only after the Virtual Machine Manager package loads the kvm
  modules, which can come after Container Manager starts containers at boot. A container
  started with `--device /dev/kvm` then fails with `error gathering device information
  while adding custom device "/dev/kvm": no such file or directory`, and Docker does not
  retry it, so the wrapper stays down until someone starts it by hand. Grant the device by
  number instead and create the node once the module is loaded:

  ```yaml
  wrapper-manager:
    device_cgroup_rules:
      - "c 10:232 rwm"
    entrypoint:
      - sh
      - -c
      - |
        until [ -e /sys/class/misc/kvm/dev ]; do sleep 5; done
        mm=$$(cat /sys/class/misc/kvm/dev)
        [ -e /dev/kvm ] || mknod /dev/kvm c "$${mm%%:*}" "$${mm##*:}"
        exec "$$@"
      - sh
    command: [wrapper-manager-qemu, --host, 0.0.0.0, --host-port, "8080"]
  ```

- Start the launcher with `--host 0.0.0.0` so the published port reaches it.
- The QEMU in the container must have the `user` (slirp) network backend. DSM's own QEMU
  8.1.5 lacks it; Alpine's `qemu-system-x86_64` package has it.
- On a Synology DS923+ (DSM 7.3.2), a guest started this way answered `/status` with
  `ready: true`, kept its Apple account login when the container was recreated, and
  served downloads.

`deploy/docker-compose.yml` has both as commented services. To use one, uncomment it,
start it, and set Settings › Account › Session service (`wrapper.address`) to its URL,
then restart from the notice:

- wrapper-manager as a compose service: `http://wrapper-manager:8080`. It keeps its
  accounts and the wrapper-lite payload in the `wrapper-data` volume; the first start
  downloads the payload release asset it pins from GitHub, so it needs internet access. Log in on the
  console's Account page, then check that `GET /api/v1/wrapper/status` lists a region and `GET /api/v1/accounts` the account.
- wrapper-lite as a compose service: `http://wrapper-lite:12340`. Put `USERNAME` and
  `PASSWORD` in a `.env` file next to the compose file for the first start, which logs
  in; with a 2FA code, write it to `2fa.txt` in the mounted data directory. The image
  build downloads the Android NDK and is slow.
- wrapper-lite on the host: keep the default `http://host.docker.internal:12340`. The
  compose file's `extra_hosts: host-gateway` entry makes that name resolvable on Linux
  too. Start it with `--host 0.0.0.0` so the container can reach it, as `--host` defaults
  to `127.0.0.1`.
- Outside Docker, set `wrapper.address` in `config.yaml` to the URL, `http://127.0.0.1:12340`
  by default. A bare `host:port` fails startup, and `https://` verifies the certificate
  against the system trust store.

The backend reads each account's media-user-token from the wrapper over HTTP, so station
downloads, private playlist covers and library sync need nothing mounted or pasted
([configuration.md](configuration.md#the-media-user-token)): `GET /token?instance=<id>` on a
wrapper-manager, `GET /token` on amdl's wrapper-lite fork, both at `wrapper.address`. It
keeps its own copy of the last answer in the database volume (`data/db/usertoken/`, mode
0600), which carries it through a wrapper restart. A wrapper without that route (upstream
wrapper-lite) gives the backend no token: albums, songs and playlists still download;
stations, private playlist covers, library sync and the Apple library do not work.

wrapper-lite's API has no authentication, upstream says so, and wrapper-manager's README
documents none, so keep both ports off any network you do not trust, as with this
service's own.

## Releases

Releases are cut from `main` by running the `Release` workflow manually
(`workflow_dispatch`) with an explicit version (e.g. `v2.2.0` or `v2.2.0-rc.3`):

- **Stable releases** run the full parallel CI gate (with a 2-shard race
  detector), CLI cross-builds, and desktop packaging from the selected commit,
  verify all binaries, installers, and signed update manifests on a draft
  release before publishing atomically, and then cascade into `Docker Publish`.
- **Prereleases / RCs** fast-track directly from `main` with no prep PR needed:
  by default (`run_gates=auto`, `publish_docker=auto`), they skip duplicate CI
  gates and Docker image publishing (opt in with `run_gates=true` or
  `publish_docker=true`, or trigger `Docker Publish` manually against the tag).

Pushing a tag does not trigger a release.

Release notes are rendered in one pass by `.github/scripts/render-release-notes.mjs`,
reading curated bilingual (English + Simplified Chinese) notes from the repository
first:

```text
.github/release-notes/<version>.md
```

`v2.2.0-rc.1` uses `.github/release-notes/v2.2.0-rc.1.md`. When that file is
missing or empty, the workflow uses an optional `notes` dispatch input or falls
back to generating a bilingual changelog from commits via
`.github/scripts/generate-changelog.js`. In every case,
`render-release-notes.mjs` appends the bilingual packages and install
footer (omitting the Docker image
reference when `publish_docker` is disabled).

`Docker Publish` builds linux/amd64 + linux/arm64 for `deploy/server/Dockerfile` and pushes
to `ghcr.io/amdl-web/apple-music-downloader` with tags `{version}`, `{major}.{minor}`
and, conditionally, `latest`, plus the `linux/amd64` all-in-one NAS image from
`deploy/server/Dockerfile.allinone` under `{version}-allinone`, `{major}.{minor}-allinone`
and, conditionally, `latest-allinone`. It can also be dispatched manually against an existing tag
to re-issue an image; manual runs do **not** move `latest` unless you tick the option, so
re-publishing an old version cannot drag `latest` backwards. Releases published by hand
from the GitHub UI trigger it too, and prereleases never move `latest`.
