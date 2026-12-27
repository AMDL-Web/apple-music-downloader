// Shared by the independent Web and desktop publishers. Only a confirmed
// missing object may initialize a new index. Other errors stop publication.
const PURGE_BATCH_SIZE = 30;

function missingObject(stderr) {
  if (stderr.trimStart().startsWith("{")) {
    try {
      const { error } = JSON.parse(stderr);
      return error?.kind === "api" && error.status === 404 && error.errors?.[0]?.code === 10007;
    } catch {
      return false;
    }
  }
  return stderr.includes("[10007] The specified key does not exist") && stderr.includes("404 Not Found");
}

function execCF(spawn, args) {
  let result;
  for (let attempt = 0; attempt < 3; attempt++) {
    result = spawn("cf", args, { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], maxBuffer: 16 << 20 });
    if (result.status === 0 || !/fetch failed|ECONNRESET|ETIMEDOUT/.test(result.stderr || "") || attempt === 2) break;
    Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 1000 * (attempt + 1));
  }
  if (result.error) throw result.error;
  return result;
}

export function r2(spawn, bucket, action, key, file) {
  const args = ["r2", "objects", action, key, "--bucket-name", bucket];
  if (action === "put") args.push("--file", file);
  if (action === "delete") args.push("--force");
  const result = execCF(spawn, args);
  if (result.status === 0) return result.stdout;
  if (action !== "put" && result.status === 1 && missingObject(result.stderr || "")) return null;
  throw new Error(`cf ${action} ${key} failed: ${result.stderr || result.signal || result.status}`);
}

export function purgeCache(spawn, urls, zone) {
  if (!zone) return;
  const unique = [...new Set(urls)];
  if (!unique.length) return;
  for (let i = 0; i < unique.length; i += PURGE_BATCH_SIZE) {
    const files = unique.slice(i, i + PURGE_BATCH_SIZE);
    const result = execCF(spawn, ["cache", "purge", "-z", zone, "-f", "--body", JSON.stringify({ files })]);
    if (result.status !== 0) {
      throw new Error(`cf cache purge failed: ${result.stderr || result.signal || result.status}`);
    }
  }
}
