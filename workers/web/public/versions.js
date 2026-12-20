export const channels = ["stable", "rc", "main"];
export const title = b => b.channel === "main" ? `main · ${b.commit.slice(0, 8)}` : b.version;

export function visibleBuilds(builds, allowedChannels = channels) {
  const allowed = new Set(allowedChannels);
  return builds.filter(b => allowed.has(b.channel));
}

export function selectBuild(builds, query, last) {
  const keys = ["channel", "version", "commit"].filter(k => query.has(k));
  if (keys.length) {
    if (keys.length !== 1 || query.getAll(keys[0]).length !== 1) return null;
    const key = keys[0], value = query.get(key);
    if (key === "channel") return builds.find(b => b.channel === value);
    if (key === "version") return builds.find(b => b.channel !== "main" && b.version === value);
    if (!/^[a-f0-9]{7,40}$/i.test(value)) return null;
    const matches = builds.filter(b => b.commit.startsWith(value.toLowerCase()));
    return matches.length === 1 ? matches[0] : null;
  }
  return builds.find(b => b.id === last) || builds.find(b => b.channel === channels[0]) || builds[0];
}

export function relay(value) {
  if (!value.trim()) return "";
  const url = new URL(value);
  if (url.protocol !== "wss:" || url.username || url.password || url.hash) throw new Error("wss");
  return url.href;
}
