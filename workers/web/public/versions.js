export const channels = ["stable", "rc", "main"];
export const DEFAULT_CHECK_INTERVAL_SECONDS = Object.freeze({ stable: 7200, rc: 1800, main: 900 });
export const title = b => b.channel === "main" ? `main · ${b.commit.slice(0, 8)}` : b.version;

// Return the background update-check interval in milliseconds for an active
// update channel (0 for pinned historical builds with no tracked channel).
export function checkIntervalMs(channel, overrides) {
  if (!channels.includes(channel)) return 0;
  const raw = overrides && Number.isInteger(overrides[channel]) && overrides[channel] >= 60
    ? overrides[channel]
    : DEFAULT_CHECK_INTERVAL_SECONDS[channel];
  return raw * 1000;
}

const tagRe = /^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-rc\.(0|[1-9]\d*))?$/;

export function compareSemverTag(a, b) {
  const ma = tagRe.exec(String(a || ""));
  const mb = tagRe.exec(String(b || ""));
  if (!ma && !mb) return 0;
  if (!ma) return -1;
  if (!mb) return 1;
  for (let i = 1; i <= 3; i++) {
    const diff = Number(ma[i]) - Number(mb[i]);
    if (diff !== 0) return diff;
  }
  const aRC = ma[4] ? Number(ma[4]) : null;
  const bRC = mb[4] ? Number(mb[4]) : null;
  if (aRC === null && bRC === null) return 0;
  if (aRC === null) return 1; // stable vX.Y.Z > vX.Y.Z-rc.N
  if (bRC === null) return -1;
  return aRC - bRC;
}

export function visibleBuilds(builds, allowedChannels = channels) {
  const allowed = new Set(allowedChannels);
  return builds.filter(b => allowed.has(b.channel));
}

function latestInChannel(builds, ch) {
  const group = builds.filter(b => b.channel === ch);
  if (!group.length) return null;
  if (ch === "main") {
    group.sort((a, b) => Date.parse(b.date || 0) - Date.parse(a.date || 0));
  } else {
    group.sort((a, b) => compareSemverTag(b.version, a.version));
  }
  return group[0];
}

// Resolve an update channel to its active build.
// - "stable" tracks the highest semver stable release.
// - "rc" tracks the highest semver across both "stable" and "rc" releases, so
//   a newer stable release automatically supersedes an older RC.
// - "main" tracks the newest main-branch commit build.
export function resolveChannel(builds, channel, allowedChannels = channels) {
  const order = Array.isArray(allowedChannels) && allowedChannels.length ? allowedChannels : channels;
  if (!order.includes(channel)) return null;
  const visible = visibleBuilds(builds, order);
  if (channel === "main") return latestInChannel(visible, "main");
  if (channel === "stable") return latestInChannel(visible, "stable");
  if (channel === "rc") {
    const stableHead = latestInChannel(visible, "stable");
    const rcHead = latestInChannel(visible, "rc");
    if (stableHead && rcHead) {
      return compareSemverTag(rcHead.version, stableHead.version) > 0 ? rcHead : stableHead;
    }
    return rcHead || stableHead;
  }
  return null;
}

// Return the selectable update channels in display order with their currently
// resolved builds (used by Settings -> Update channel).
export function channelOptions(builds, allowedChannels = channels) {
  const order = Array.isArray(allowedChannels) && allowedChannels.length ? allowedChannels : channels;
  return order
    .map(channel => ({ channel, build: resolveChannel(builds, channel, order) }))
    .filter(entry => entry.build);
}

// Return the active top-level channel heads in display order.
// An RC build is promoted as a top-level choice only when it is strictly ahead
// of the latest stable release (or when no stable build is published yet);
// older RCs remain accessible under history and explicit ?version= links.
export function channelHeads(builds, allowedChannels = channels) {
  const order = Array.isArray(allowedChannels) && allowedChannels.length ? allowedChannels : channels;
  const visible = visibleBuilds(builds, order);
  const byChannel = new Map();
  for (const ch of order) {
    const head = latestInChannel(visible, ch);
    if (head) byChannel.set(ch, head);
  }
  const stableHead = byChannel.get("stable") || null;
  const rcHead = byChannel.get("rc") || null;
  if (stableHead && rcHead && compareSemverTag(rcHead.version, stableHead.version) <= 0) {
    byChannel.delete("rc");
  }
  return order.map(ch => byChannel.get(ch)).filter(Boolean);
}

export function selectBuild(builds, query, last) {
  const keys = ["channel", "version", "commit"].filter(k => query.has(k));
  if (keys.length) {
    if (keys.length !== 1 || query.getAll(keys[0]).length !== 1) return null;
    const key = keys[0], value = query.get(key);
    if (key === "channel") return resolveChannel(builds, value);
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
