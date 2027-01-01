// Shared by the independent Web and desktop publishers. Only a confirmed
// missing object may initialize a new index. Other errors stop publication.
const PURGE_BATCH_SIZE = 30;
const MAX_CF_ATTEMPTS = 4;
const RETRYABLE_TRANSPORT_RE = /fetch failed|ECONNRESET|ETIMEDOUT|EAI_AGAIN|ECONNREFUSED|EPIPE|socket hang up|UND_ERR_(?:CONNECT_TIMEOUT|HEADERS_TIMEOUT|BODY_TIMEOUT|SOCKET)/i;
const RETRYABLE_TEXT_HTTP_RE = /\b(?:429 Too Many Requests|500 Internal Server Error|502 Bad Gateway|503 Service Unavailable|504 Gateway Timeout)\b|\[10001\][^\n]*internal error/i;

function parseCFError(stderr) {
  const text = String(stderr || "").trim();
  if (!text) return null;
  const candidates = text.startsWith("{") ? [text] : [];
  for (const line of text.split(/\r?\n/).reverse()) {
    const trimmed = line.trim();
    if (trimmed.startsWith('{"error":')) candidates.push(trimmed);
  }
  for (const candidate of candidates) {
    try {
      const parsed = JSON.parse(candidate);
      if (parsed?.error && typeof parsed.error === "object") return parsed.error;
    } catch {
      // Keep scanning fallback lines.
    }
  }
  return null;
}

function missingObject(stderr, action) {
  const text = String(stderr || "");
  const error = parseCFError(text);
  if (error) {
    if (error.kind !== "api" || error.errors?.[0]?.code !== 10007) return false;
    // `cf r2 objects delete` reports an already-absent key with status 200 and
    // code 10007, while `get` must still require HTTP 404 before bootstrapping.
    return action === "delete"
      ? error.status === 404 || error.status === 200
      : error.status === 404;
  }
  if (!text.includes("[10007] The specified key does not exist")) return false;
  return action === "delete"
    ? text.includes("404 Not Found") || text.includes("200 OK")
    : text.includes("404 Not Found");
}

function isRetryableCFError(stderr) {
  const text = String(stderr || "");
  if (!text) return false;
  if (RETRYABLE_TRANSPORT_RE.test(text)) return true;
  const error = parseCFError(text);
  if (error) {
    if (error.kind === "network" || error.kind === "timeout") return true;
    const status = Number(error.status);
    return error.kind === "api" && (status === 429 || (status >= 500 && status < 600));
  }
  return RETRYABLE_TEXT_HTTP_RE.test(text);
}

function defaultSleep(ms) {
  Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
}

function execCF(spawn, args, { sleep = defaultSleep, maxAttempts = MAX_CF_ATTEMPTS } = {}) {
  let result;
  for (let attempt = 0; attempt < maxAttempts; attempt++) {
    result = spawn("cf", args, { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], maxBuffer: 16 << 20 });
    if (result.error) throw result.error;
    if (result.status === 0 || !isRetryableCFError(result.stderr) || attempt === maxAttempts - 1) break;
    sleep(1000 * (2 ** attempt));
  }
  return result;
}

export function r2(spawn, bucket, action, key, file, options) {
  const args = ["r2", "objects", action, key, "--bucket-name", bucket];
  if (action === "put") args.push("--file", file);
  if (action === "delete") args.push("--force");
  const result = execCF(spawn, args, options);
  if (result.status === 0) return result.stdout;
  if (action !== "put" && result.status === 1 && missingObject(result.stderr || "", action)) return null;
  throw new Error(`cf ${action} ${key} failed: ${result.stderr || result.signal || result.status}`);
}

export function purgeCache(spawn, urls, zone, options) {
  if (!zone) return;
  const unique = [...new Set(urls)];
  if (!unique.length) return;
  for (let i = 0; i < unique.length; i += PURGE_BATCH_SIZE) {
    const files = unique.slice(i, i + PURGE_BATCH_SIZE);
    const result = execCF(spawn, ["cache", "purge", "-z", zone, "-f", "--body", JSON.stringify({ files })], options);
    if (result.status !== 0) {
      throw new Error(`cf cache purge failed: ${result.stderr || result.signal || result.status}`);
    }
  }
}
