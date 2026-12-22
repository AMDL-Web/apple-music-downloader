// Zero-PII, cookie-free edge telemetry helper backed by Cloudflare Workers
// Analytics Engine (optional DEMO_AE binding; no-op when unbound).

const MAX_BLOB_LEN = 128;

function safeBlob(value) {
  if (value === null || value === undefined) return "";
  const text = String(value).trim();
  return text.length > MAX_BLOB_LEN ? text.slice(0, MAX_BLOB_LEN) : text;
}

function safeNum(value) {
  return typeof value === "number" && Number.isFinite(value) ? value : 0;
}

export function extractCfGeo(request) {
  const cf = request && typeof request === "object" ? request.cf : null;
  return {
    colo: safeBlob(cf?.colo),
    country: safeBlob(cf?.country),
  };
}

export function classifyBuildFileKind(file) {
  if (typeof file !== "string") return "other";
  if (file.includes("amdl-app") && (file.endsWith(".wasm") || file.endsWith(".wasm.br"))) {
    return "app_wasm";
  }
  if (file.includes("amdl-backend") && (file.endsWith(".wasm") || file.endsWith(".wasm.br"))) {
    return "backend_wasm";
  }
  if (file.endsWith(".wasm") || file.endsWith(".wasm.br")) return "single_wasm";
  const ext = file.split(".").pop()?.toLowerCase() || "";
  if (["js", "css", "html", "png"].includes(ext)) return ext;
  return "other";
}

export function classifyWispHostCategory(hostsSeen) {
  if (!hostsSeen || hostsSeen.size === 0) return "none";
  let hasApple = false;
  let hasMzstatic = false;
  let hasOther = false;
  for (const h of hostsSeen) {
    const lower = String(h || "").toLowerCase();
    if (lower === "s.mzstatic.com" || lower.endsWith(".mzstatic.com")) {
      hasMzstatic = true;
    } else if (lower === "apple.com" || lower.endsWith(".apple.com")) {
      hasApple = true;
    } else if (lower) {
      hasOther = true;
    }
  }
  const kinds = Number(hasApple) + Number(hasMzstatic) + Number(hasOther);
  if (kinds > 1) return "mixed";
  if (hasApple) return "apple";
  if (hasMzstatic) return "mzstatic";
  if (hasOther) return "other";
  return "none";
}

export function recordHttpTelemetry(env, request, info) {
  const ae = env?.DEMO_AE;
  if (!ae || typeof ae.writeDataPoint !== "function") return;
  const { colo, country } = extractCfGeo(request);
  const eventType = safeBlob(info?.eventType || "http");
  try {
    ae.writeDataPoint({
      indexes: [eventType],
      blobs: [
        eventType,
        safeBlob(info?.detail),
        safeBlob(info?.cacheStatus || "NONE"),
        safeBlob(info?.buildId ? String(info.buildId).slice(0, 12) : ""),
        colo,
        country,
        safeBlob(request?.method || "GET"),
      ],
      doubles: [
        safeNum(info?.status),
        Math.max(0, Math.round(safeNum(info?.durationMs))),
        Math.max(0, Math.round(safeNum(info?.bytes))),
      ],
    });
  } catch {
    // Telemetry must never break live requests.
  }
}

export function recordWispTelemetry(env, request, info) {
  const ae = env?.DEMO_AE;
  if (!ae || typeof ae.writeDataPoint !== "function") return;
  const { colo, country } = extractCfGeo(request);
  const eventType = safeBlob(info?.eventType || "wisp_session");
  try {
    ae.writeDataPoint({
      indexes: [eventType],
      blobs: [
        eventType,
        safeBlob(info?.reason),
        safeBlob(info?.hostCategory || "none"),
        safeBlob(info?.closeCode),
        colo,
        country,
        "",
      ],
      doubles: [
        Math.max(0, Math.round(safeNum(info?.durationMs))),
        Math.max(0, Math.round(safeNum(info?.streamsOpened))),
        Math.max(0, Math.round(safeNum(info?.streamsBlocked))),
        Math.max(0, Math.round(safeNum(info?.streamsTimeout))),
        Math.max(0, Math.round(safeNum(info?.streamsFailed))),
        Math.max(0, Math.round(safeNum(info?.bytesUp))),
        Math.max(0, Math.round(safeNum(info?.bytesDown))),
        Math.max(0, Math.round(safeNum(info?.maxConcurrentStreams))),
      ],
    });
  } catch {
    // Telemetry must never break live relay traffic.
  }
}
