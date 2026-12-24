# amdl-wisp-relay (`wisp.amdl.dev`)

Source code for the zero-knowledge [Wisp v1](https://github.com/MercuryWorkshop/wisp-protocol) TCP relay used by AMDL's browser app (Wasm) and `amdl-extension` for Apple control-plane endpoints that cannot be reached directly from browser `fetch()` due to CORS, forbidden headers, or Apple's private GSA root CAs.

## Security & Privacy Model

- **Zero-knowledge TLS tunnel**: The browser establishes TLS 1.2/1.3 end-to-end inside WebAssembly (`crypto/tls` + Apple Root CAs) or `amcore-hiro-ts/net`. This Worker forwards raw encrypted TCP bytes over `cloudflare:sockets` and never terminates TLS, so it cannot read Apple IDs, passwords, 2FA codes, cookies, tokens, or FairPlay keys.
- **Strict destination allowlist**: Outbound TCP is limited to `*.apple.com:443`, `s.mzstatic.com:443` (Store sign-in certificate `/sap/setupCert.plist`), and `amp.shazam.com:443` (acoustic fingerprint matching). The relay cannot inspect HTTPS paths; no other `mzstatic.com` or `shazam.com` hosts are allowed.
- **Control-plane only**: Audio CDN segments, album covers, and motion artwork fetch directly from the browser via CORS `fetch()` without consuming relay bandwidth.
- **Abuse limits**: 24 concurrent streams per WebSocket, token-bucket connect rate limiting (30 burst, 5/s refill), and 120 s idle stream timeout.

## Automated Deployment (Cloudflare Workers Builds)

The default public instance (`wss://wisp.amdl.dev/wisp/`) is built and deployed directly from this directory in `AMDL-Web/apple-music-downloader` via Cloudflare Workers Builds:

- **Root directory**: `workers/wisp`
- **Build command**: `pnpm typecheck`
- **Deploy command**: `pnpm exec wrangler deploy`
- **Watch paths**: `workers/wisp/*`

## Self-Hosting

```bash
cd workers/wisp
pnpm install
```

Update `name`, `routes` (or set `"workers_dev": true` and remove `routes`) in [`wrangler.jsonc`](./wrangler.jsonc), then deploy to your own Cloudflare account:

```bash
pnpm run deploy
```

Set your deployed URL (`wss://<your-host>/wisp/`) via `?wisp=...` in the browser app or in `amdl-extension` **Options → Login relay**.
