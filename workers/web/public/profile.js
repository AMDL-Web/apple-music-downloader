const key = "amdl:demo:profile";
const buildSchemasKey = "amdl:demo:buildSchemas";
const validName = /^amdl-demo-(?:shared|v[1-9]\d*|[0-9a-f]{64})$/;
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

// Choose the shared database by default so forward upgrades migrate in place.
// When opening an older build whose max schema lags behind the shared DB, give
// it a clean per-schema database so the newer shared DB remains untouched.
export function selectDatabaseForBuild(storage, previousID, buildID, sharedSchemaVersion = 0) {
  const primary = profileDatabase(storage, previousID);
  const maxSchema = getBuildSchema(storage, buildID);
  if (maxSchema > 0 && Number.isInteger(sharedSchemaVersion) && sharedSchemaVersion > maxSchema) {
    return { database: schemaDatabase(maxSchema), isolated: true };
  }
  return { database: primary, isolated: false };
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
