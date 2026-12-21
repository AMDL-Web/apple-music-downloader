const key = "amdl:demo:profile";
const buildSchemasKey = "amdl:demo:buildSchemas";
const knownDatabasesKey = "amdl:demo:databases";
const validName = /^amdl-demo-(?:shared|v[1-9]\d*|p[1-9]\d*|[0-9a-f]{64})$/;
const newerSchemaPattern = /database schema version (\d+) is newer than this build supports \((\d+)\)/i;

export function isValidProfileDatabase(name) {
  return typeof name === "string" && validName.test(name);
}

// The original launcher named databases after bundles. Adopt the last one
// in place, even if that bundle has retired. Never copy or merge SQLite files.
export function profileDatabase(storage, previousID) {
  const pinned = storage.getItem(key);
  if (pinned) {
    if (!validName.test(pinned)) throw Error("Invalid AMDL storage profile");
    return pinned;
  }
  const name = /^[0-9a-f]{64}$/.test(previousID) ? `amdl-demo-${previousID}` : "amdl-demo-shared";
  storage.setItem(key, name);
  return name;
}

export function schemaDatabase(schemaVersion) {
  const n = Number(schemaVersion);
  if (!Number.isInteger(n) || n <= 0) throw Error("Invalid schema version");
  return `amdl-demo-v${n}`;
}

export function nextProfileDatabase(existingNames = []) {
  const used = new Set(existingNames.filter(isValidProfileDatabase));
  for (let i = 1; i < 10000; i++) {
    const candidate = `amdl-demo-p${i}`;
    if (!used.has(candidate)) return candidate;
  }
  throw Error("No free database profile slot");
}

function readKnownDatabases(storage) {
  try {
    const raw = storage.getItem(knownDatabasesKey);
    const parsed = raw ? JSON.parse(raw) : null;
    if (!Array.isArray(parsed)) return [];
    return parsed.filter(isValidProfileDatabase);
  } catch {
    return [];
  }
}

export function listKnownDatabases(storage, discoveredNames = [], activeName = "") {
  const seen = new Set();
  const ordered = [];
  const add = name => {
    if (!isValidProfileDatabase(name) || seen.has(name)) return;
    seen.add(name);
    ordered.push(name);
  };
  const pinned = storage.getItem(key);
  if (pinned) add(pinned);
  add(activeName);
  for (const name of readKnownDatabases(storage)) add(name);
  for (const name of discoveredNames) add(name);
  return ordered;
}

export function rememberDatabase(storage, name) {
  if (!isValidProfileDatabase(name)) return;
  try {
    const list = readKnownDatabases(storage);
    if (list.includes(name)) return;
    list.push(name);
    storage.setItem(knownDatabasesKey, JSON.stringify(list));
  } catch { /* Ignore storage quota errors. */ }
}

export function forgetDatabase(storage, name) {
  if (!name) return;
  try {
    const list = readKnownDatabases(storage).filter(item => item !== name);
    storage.setItem(knownDatabasesKey, JSON.stringify(list));
  } catch { /* Ignore storage quota errors. */ }
}

export function formatDatabaseLabel(name, schemaVersion, labels) {
  const suffix = Number.isInteger(schemaVersion) && schemaVersion > 0 ? ` · v${schemaVersion}` : "";
  const schemaMatch = /^amdl-demo-v([1-9]\d*)$/.exec(name);
  if (schemaMatch) return `Schema v${schemaMatch[1]}`;
  const profileMatch = /^amdl-demo-p([1-9]\d*)$/.exec(name);
  if (profileMatch) return `${labels.profile} #${profileMatch[1]}${suffix}`;
  return `${labels.default}${suffix}`;
}

export function parseNewerSchemaError(message) {
  const match = newerSchemaPattern.exec(String(message || ""));
  if (!match) return null;
  const dbVersion = Number(match[1]);
  const supportedVersion = Number(match[2]);
  if (!Number.isInteger(dbVersion) || !Number.isInteger(supportedVersion) || supportedVersion <= 0 || dbVersion <= supportedVersion) {
    return null;
  }
  return { dbVersion, supportedVersion };
}

function readBuildSchemas(storage) {
  try {
    const raw = storage.getItem(buildSchemasKey);
    const parsed = raw ? JSON.parse(raw) : null;
    return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? parsed : {};
  } catch {
    return {};
  }
}

export function getBuildSchema(storage, buildID) {
  if (!buildID) return 0;
  const n = Number(readBuildSchemas(storage)[buildID]);
  return Number.isInteger(n) && n > 0 ? n : 0;
}

export function recordBuildSchema(storage, buildID, schemaVersion) {
  const n = Number(schemaVersion);
  if (!buildID || !Number.isInteger(n) || n <= 0) return;
  try {
    const map = readBuildSchemas(storage);
    map[buildID] = n;
    storage.setItem(buildSchemasKey, JSON.stringify(map));
  } catch { /* Ignore storage quota errors. */ }
}

// Choose the preferred or shared database by default so forward upgrades migrate
// in place. When opening an older build whose max schema lags behind the target
// DB, route it to a clean per-schema database so the newer DB stays untouched.
export function selectDatabaseForBuild(storage, previousID, buildID, targetSchemaVersion = 0, preferredDB = "") {
  const base = isValidProfileDatabase(preferredDB) ? preferredDB : profileDatabase(storage, previousID);
  const maxSchema = getBuildSchema(storage, buildID);
  if (maxSchema > 0 && Number.isInteger(targetSchemaVersion) && targetSchemaVersion > maxSchema) {
    return { database: schemaDatabase(maxSchema), isolated: true };
  }
  return { database: base, isolated: false };
}

// Read SQLite PRAGMA user_version (big-endian uint32 at byte offset 60).
export function readSQLiteUserVersion(raw) {
  if (!raw) return 0;
  const bytes = raw instanceof Uint8Array
    ? raw
    : (ArrayBuffer.isView(raw)
      ? new Uint8Array(raw.buffer, raw.byteOffset, raw.byteLength)
      : (raw instanceof ArrayBuffer ? new Uint8Array(raw) : null));
  if (!bytes || bytes.byteLength < 64) return 0;
  const magic = "SQLite format 3\0";
  for (let i = 0; i < magic.length; i++) {
    if (bytes[i] !== magic.charCodeAt(i)) return 0;
  }
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  return view.getUint32(60, false);
}
