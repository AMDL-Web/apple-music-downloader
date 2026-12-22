import { connect } from "cloudflare:sockets";
import { serveBuild, unavailable } from "./router.mjs";
import { applyRuntimeEnvOverrides } from "./runtime-config.mjs";
import { recordHttpTelemetry } from "./telemetry.mjs";
import { WISP_PATHS, handleWisp } from "./wisp.mjs";

function parseInstanceConfig(raw) {
  if (typeof raw !== "string" || !raw.trim()) return undefined;
  try {
    const parsed = JSON.parse(raw);
    return parsed && typeof parsed === "object" ? parsed : undefined;
  } catch (error) {
    console.error("Invalid INSTANCE_CONFIG JSON", error.message);
    return undefined;
  }
}

export default {
  async fetch(request, env, ctx) {
    const url = new URL(request.url);
    if (WISP_PATHS.has(url.pathname)) {
      return handleWisp(request, env, { connect });
    }
    if (!["GET", "HEAD"].includes(request.method)) return unavailable(405);
    const startedAt = Date.now();
    try {
      const ttl = Number(env.PAGE_CACHE_TTL);
      const baseInstance = parseInstanceConfig(env.INSTANCE_CONFIG);
      const { instance, overrideRev } = applyRuntimeEnvOverrides(baseInstance, env);
      const baseRev = typeof env.TEMPLATE_REV === "string" ? env.TEMPLATE_REV.trim() : "";
      const templateRev = overrideRev ? `${baseRev || "rt"}-${overrideRev}` : baseRev;
      return await serveBuild(request, env.BUILDS, caches.default, ctx, {
        pageCacheTTL: Number.isFinite(ttl) && ttl > 0 ? Math.floor(ttl) : 60,
        instance,
        templateRev,
        env,
      });
    } catch (error) {
      console.error("Web asset unavailable", error.name, error.message);
      recordHttpTelemetry(env, request, {
        eventType: "error",
        detail: error?.name || "exception",
        cacheStatus: "NONE",
        status: 502,
        durationMs: Date.now() - startedAt,
      });
      return unavailable(502);
    }
  },
};
