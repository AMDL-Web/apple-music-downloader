import { spawnSync } from "node:child_process";
import { copyFileSync, existsSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));

export function selectDeployTool(env = process.env) {
  const hasProfile = typeof env.AMDL_WEB_PROFILE === "string" && env.AMDL_WEB_PROFILE.trim() !== "";
  const hasConfig = typeof env.AMDL_WEB_CONFIG === "string" && env.AMDL_WEB_CONFIG.trim() !== "";
  return hasProfile || hasConfig ? "cf" : "wrangler";
}

function syncIcon() {
  const src = resolve(here, "../../apps/desktop/icon.png");
  if (existsSync(src)) {
    copyFileSync(src, join(here, "public", "icon.png"));
  }
}

function binPath(tool) {
  const ext = process.platform === "win32" ? ".cmd" : "";
  const local = join(here, "node_modules", ".bin", `${tool}${ext}`);
  return existsSync(local) ? local : tool;
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  syncIcon();
  const tool = selectDeployTool(process.env);
  const res = spawnSync(binPath(tool), ["deploy", ...process.argv.slice(2)], {
    cwd: here,
    stdio: "inherit",
  });
  if (res.error) throw res.error;
  process.exit(res.status ?? 1);
}
