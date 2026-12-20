const key = "amdl:demo:profile";
const validName = /^amdl-demo-(?:shared|[0-9a-f]{64})$/;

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
