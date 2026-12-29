import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash, generateKeyPairSync, sign as cryptoSign } from "node:crypto";
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { loadInstanceConfig } from "./config.mjs";
import {
  DESKTOP_CHANNELS_KEY,
  DESKTOP_INDEX_KEY,
  buildDesktopChannelsIndex,
  compareSemver,
  publishDesktop,
  publishDesktopChannels,
  runDesktopCLI,
} from "./publish-desktop.mjs";
import { serveBuild } from "./router.mjs";

const DAY = 86_400_000;
const BASE_TIME = Date.parse("2026-12-01T00:00:00Z");
const atDays = days => new Date(BASE_TIME + days * DAY);

function makeEd25519Keypair() {
  const { publicKey, privateKey } = generateKeyPairSync("ed25519");
  const spki = publicKey.export({ format: "der", type: "spki" });
  const rawPub = spki.subarray(spki.length - 32);
  return { publicKey, privateKey, publicKeyBase64: rawPub.toString("base64") };
}

function signArchive(privateKey, target, versionNoV, bytes) {
  const digest = createHash("sha256").update(bytes).digest();
  const statement = Buffer.from(
    `mygo-update-file-2\napp me.lyjw.amdl\nkind archive\ntarget ${target}\nversion ${versionNoV}\nfrom \nsha256 ${digest.toString("hex")}\n`,
  );
  return {
    signature: cryptoSign(null, digest, privateKey).toString("base64"),
    signature2: cryptoSign(null, statement, privateKey).toString("base64"),
  };
}

function makeGitRepo(t, commits) {
  const dir = mkdtempSync(join(tmpdir(), "amdl-desk-git-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const git = (args, extraEnv = {}) => {
    const res = spawnSync("git", args, {
      cwd: dir,
      encoding: "utf8",
      env: {
        ...process.env,
        GIT_AUTHOR_NAME: "Test Author",
        GIT_AUTHOR_EMAIL: "test@example.com",
        GIT_COMMITTER_NAME: "Test Author",
        GIT_COMMITTER_EMAIL: "test@example.com",
        ...extraEnv,
      },
    });
    assert.equal(res.status, 0, `git ${args.join(" ")} failed: ${res.stderr}`);
    return res.stdout.trim();
  };
  git(["init", "-b", "main"]);
  const shas = [];
  for (let i = 0; i < commits.length; i++) {
    const c = typeof commits[i] === "string" ? { msg: commits[i], date: atDays(i + 1).toISOString() } : commits[i];
    writeFileSync(join(dir, "file.txt"), `rev-${i}-${c.msg}\n`);
    git(["add", "file.txt"]);
    git(["commit", "-m", c.msg], {
      GIT_AUTHOR_DATE: c.date,
      GIT_COMMITTER_DATE: c.date,
    });
    shas.push(git(["rev-parse", "HEAD"]));
  }
  return { dir, shas, git };
}

function stageMainBuild(t, { version, sha, keypair, patch = "", repo = "AMDL-Web/apple-music-downloader", mutate } = {}) {
  const root = mkdtempSync(join(tmpdir(), "amdl-desk-staged-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const versionNoV = version.replace(/^v/, "");
  const targets = [
    { target: "darwin-arm64", stageDir: "main-desktop-macOS-arm64" },
    { target: "linux-amd64", stageDir: "main-desktop-Linux-amd64" },
  ];
  const archives = new Map();
  for (const { target, stageDir } of targets) {
    const pkgDir = join(root, stageDir, "packages");
    const manDir = join(root, stageDir, "manifests");
    mkdirSync(pkgDir, { recursive: true });
    mkdirSync(manDir, { recursive: true });
    const archiveName = `amdl-desktop-${versionNoV}-${target}.tar.gz`;
    const bytes = Buffer.concat([
      Buffer.from([0x1f, 0x8b, 0x08, 0x00]),
      Buffer.from(`payload:${versionNoV}:${target}:${sha}:${patch}`),
    ]);
    const sigs = keypair
      ? signArchive(keypair.privateKey, target, versionNoV, bytes)
      : {
          signature: Buffer.alloc(64, target === "darwin-arm64" ? 11 : 22).toString("base64"),
          signature2: Buffer.alloc(64, target === "darwin-arm64" ? 33 : 44).toString("base64"),
        };
    const manifest = {
      version: versionNoV,
      date: "2026-12-27T10:00:00Z",
      url: `https://github.com/${repo}/releases/download/${version}/${archiveName}`,
      size: bytes.length,
      signature: sigs.signature,
      signature2: sigs.signature2,
      deltas: [{ from: "2.8.1", url: "https://github.com/unused.delta", size: 10, signature: sigs.signature, signature2: sigs.signature2 }],
    };
    const archivePath = join(pkgDir, archiveName);
    const manifestPath = join(manDir, `update-${target}.json`);
    writeFileSync(archivePath, bytes);
    writeFileSync(manifestPath, JSON.stringify(manifest, null, 2));
    archives.set(target, { archiveName, archivePath, manifestPath, bytes, manifest });
  }
  if (mutate) mutate(root, archives);
  return { stagedDir: root, archives };
}

function makeMockEnv({ ghReleases = new Map(), cfInterceptor } = {}) {
  const objects = new Map();
  const calls = [];
  const purges = [];
  function spawn(bin, args, opts) {
    if (bin === "git") {
      return spawnSync(bin, args, opts);
    }
    if (bin === "gh") {
      calls.push(["gh", ...args]);
      if (args[0] === "release" && args[1] === "download") {
        const tag = args[2];
        const repoIdx = args.indexOf("--repo");
        const dirIdx = args.indexOf("--dir");
        const repo = args[repoIdx + 1];
        const outDir = args[dirIdx + 1];
        const patterns = [];
        for (let i = 0; i < args.length; i++) {
          if (args[i] === "--pattern") patterns.push(args[i + 1]);
        }
        const rel = ghReleases.get(`${repo}@${tag}`);
        if (!rel) return { status: 1, stderr: `release ${tag} not found` };
        for (const pat of patterns) {
          if (!Object.hasOwn(rel, pat)) {
            return { status: 1, stderr: `no assets matched ${pat}` };
          }
          const content = typeof rel[pat] === "string" ? rel[pat] : JSON.stringify(rel[pat]);
          writeFileSync(join(outDir, pat), content);
        }
        return { status: 0, stdout: "" };
      }
      return { status: 1, stderr: `unexpected gh args: ${args.join(" ")}` };
    }
    assert.equal(bin, "cf", `unexpected binary: ${bin}`);
    if (cfInterceptor) {
      const intercepted = cfInterceptor(args, { objects, calls, purges });
      if (intercepted) return intercepted;
    }
    if (args[0] === "cache" && args[1] === "purge") {
      const zoneIdx = args.indexOf("-z");
      const bodyIdx = args.indexOf("--body");
      const payload = JSON.parse(args[bodyIdx + 1]);
      assert.equal(args[zoneIdx + 1], "amdl.dev");
      assert.ok(Array.isArray(payload.files) && payload.files.length > 0 && payload.files.length <= 30);
      calls.push(["purge", payload.files]);
      purges.push(...payload.files);
      return { status: 0, stdout: '{"id":"zone"}' };
    }
    assert.deepEqual(args.slice(0, 2), ["r2", "objects"]);
    const action = args[2];
    const key = args[3];
    assert.deepEqual(args.slice(4, 6), ["--bucket-name", "amdl-demo-builds"]);
    calls.push([action, key]);
    if (action === "get") {
      if (!objects.has(key)) {
        return { status: 1, stderr: JSON.stringify({ error: { kind: "api", status: 404, errors: [{ code: 10007 }] } }) };
      }
      return { status: 0, stdout: objects.get(key).toString("utf8") };
    }
    if (action === "put") {
      assert.equal(args[6], "--file");
      objects.set(key, readFileSync(args[7]));
      return { status: 0, stdout: "" };
    }
    if (action === "delete") {
      assert.equal(args[6], "--force");
      objects.delete(key);
      return { status: 0, stdout: "" };
    }
    return { status: 1, stderr: `unknown cf action ${action}` };
  }
  const readIndex = () => JSON.parse(objects.get(DESKTOP_INDEX_KEY).toString("utf8"));
  return { objects, calls, purges, spawn, readIndex };
}

test("compareSemver orders stable, rc, main, and rc-main versions identically to MyGo", () => {
  const ordered = [
    "2.8.1",
    "2.8.2-main.763.g4da745a4",
    "2.8.2-main.764.g11111111",
    "2.8.2-rc.1",
    "2.8.2-rc.1.main.766.g560fe9bf",
    "2.8.2-rc.1.main.1000.gaaaaaaaa",
    "2.8.2-rc.2",
    "2.8.2",
    "2.8.3-main.770.gbbbbbbbb",
  ];
  for (let i = 0; i < ordered.length; i++) {
    assert.equal(compareSemver(ordered[i], `v${ordered[i]}`), 0);
    for (let j = i + 1; j < ordered.length; j++) {
      assert.ok(compareSemver(ordered[i], ordered[j]) < 0, `${ordered[i]} < ${ordered[j]}`);
      assert.ok(compareSemver(ordered[j], ordered[i]) > 0, `${ordered[j]} > ${ordered[i]}`);
    }
  }
});

test("normal Main publish validates Ed25519 signatures, adds git commit notes, uploads before atomic switch, and serves via Worker", async t => {
  const kp = makeEd25519Keypair();
  const gitRepo = makeGitRepo(t, [
    "chore: baseline commit",
    "feat: add unified desktop channel",
    "fix: polish update prompt spacing",
  ]);
  const sha1 = gitRepo.shas[0];
  const sha2 = gitRepo.shas[2];
  const ver1 = `v2.8.2-main.763.g${sha1.slice(0, 8)}`;
  const ver2 = `v2.8.2-rc.1.main.766.g${sha2.slice(0, 8)}`;

  const staged1 = stageMainBuild(t, { version: ver1, sha: sha1, keypair: kp });
  const staged2 = stageMainBuild(t, { version: ver2, sha: sha2, keypair: kp });
  const notesDir = join(gitRepo.dir, ".github", "release-notes");
  mkdirSync(notesDir, { recursive: true });
  const breaking = readFileSync(new URL("../../.github/release-notes/v2.8.1.md", import.meta.url));
  writeFileSync(join(notesDir, "v2.8.1.md"), breaking);
  const envMock = makeMockEnv();

  // First publish (bootstrap): uploads both archives BEFORE single desktop/main/index.json put, purges only amdl.dev desktop URLs.
  const res1 = await publishDesktop({
    env: {
      VERSION: ver1,
      GITHUB_SHA: sha1,
      GITHUB_REPOSITORY: "AMDL-Web/apple-music-downloader",
      MYGO_UPDATER_PUBLIC_KEY: kp.publicKeyBase64,
    },
    cwd: gitRepo.dir,
    stagedDir: staged1.stagedDir,
    spawn: envMock.spawn,
    now: atDays(10),
  });
  assert.equal(res1.action, "published");
  assert.equal(res1.kind, "main");
  const puts1 = envMock.calls.filter(([a]) => a === "put").map(([, k]) => k);
  assert.equal(puts1.length, 3);
  assert.equal(puts1[2], DESKTOP_INDEX_KEY, "index switch must happen last in one atomic put");
  assert.ok(puts1.slice(0, 2).every(k => k.startsWith(`desktop/builds/${sha1}/`)));
  assert.ok(!puts1.some(k => k.startsWith("v1/")), "must never write under web v1/ prefix");
  assert.ok(envMock.purges.includes("https://amdl.dev/updates/desktop/main/update-darwin-arm64.json"));
  assert.ok(envMock.purges.includes("https://amdl.dev/updates/desktop/main/update-linux-amd64.json"));
  assert.ok(!envMock.purges.some(u => u.includes("demo.amdl.dev")), "must never purge web demo URLs");

  // Second publish: notes include strictly the commits since sha1 (commit 2 & 3, not commit 1).
  envMock.calls.length = 0;
  envMock.purges.length = 0;
  const res2 = await publishDesktop({
    env: {
      VERSION: ver2,
      GITHUB_SHA: sha2,
      GITHUB_REPOSITORY: "AMDL-Web/apple-music-downloader",
      MYGO_UPDATER_PUBLIC_KEY: kp.publicKeyBase64,
    },
    cwd: gitRepo.dir,
    stagedDir: staged2.stagedDir,
    spawn: envMock.spawn,
    now: atDays(11),
  });
  assert.equal(res2.action, "published");
  const idx = envMock.readIndex();
  assert.equal(idx.current.version, ver2.slice(1));
  const macManifest = idx.current.manifests["darwin-arm64"];
  assert.equal(
    macManifest.url,
    `https://amdl.dev/updates/desktop/builds/${sha2}/amdl-desktop-${ver2.slice(1)}-darwin-arm64.tar.gz`,
  );
  assert.equal(macManifest.deltas, undefined, "normal main build must not leak broken GitHub delta URLs");
  for (const manifest of Object.values(idx.current.manifests)) {
    assert.equal(manifest.changelog?.[0].version, "2.8.1");
    assert.match(manifest.changelog[0].notes, /"level":"breaking","auto_install":false/);
  }
  assert.match(macManifest.notes, /feat: add unified desktop channel/);
  assert.match(macManifest.notes, /fix: polish update prompt spacing/);
  assert.doesNotMatch(macManifest.notes, /chore: baseline commit/);
  assert.match(macManifest.notes, new RegExp(`compare/${sha1.slice(0, 8)}\\.\\.\\.${sha2.slice(0, 8)}`));

  // End-to-end check: serve published manifest & archive via router.mjs serveBuild!
  const bucket = {
    async get(key) {
      const buf = envMock.objects.get(key);
      if (!buf) return null;
      return { body: buf, size: buf.length, httpEtag: '"e2e"', async json() { return JSON.parse(buf.toString("utf8")); } };
    },
  };
  const demo = loadInstanceConfig({ profile: "demo" });
  const servedManifest = await serveBuild(
    new Request("https://amdl.dev/updates/desktop/main/update-darwin-arm64.json"),
    bucket, null, null, { instance: demo },
  );
  assert.equal(servedManifest.status, 200);
  const parsedManifest = await servedManifest.json();
  assert.equal(parsedManifest.version, ver2.slice(1));
  const servedArchive = await serveBuild(new Request(parsedManifest.url), bucket, null, null, { instance: demo });
  assert.equal(servedArchive.status, 200);
  assert.deepEqual(Buffer.from(await servedArchive.arrayBuffer()), staged2.archives.get("darwin-arm64").bytes);
});

test("invalid staged inputs, tampered signatures, R2 read errors, and partial upload failures never publish a broken index", async t => {
  const kp = makeEd25519Keypair();
  const gitRepo = makeGitRepo(t, ["feat: initial"]);
  const sha = gitRepo.shas[0];
  const ver = `v2.8.2-main.10.g${sha.slice(0, 8)}`;

  // 1) Bad env vars fail before touching R2.
  const mock = makeMockEnv();
  for (const badEnv of [
    { VERSION: "2.8.2-main.10.g" + sha.slice(0, 8), GITHUB_SHA: sha }, // missing leading v
    { VERSION: "v2.8.2-main.10.g00000000", GITHUB_SHA: sha }, // short SHA mismatch
    { VERSION: "v2.8.2", GITHUB_SHA: sha }, // release tag without RELEASE=true
    { VERSION: ver, GITHUB_SHA: "not-a-sha" },
    { VERSION: ver, GITHUB_SHA: sha, RELEASE: "maybe" },
  ]) {
    const staged = stageMainBuild(t, { version: ver, sha, keypair: kp });
    await assert.rejects(
      publishDesktop({ env: badEnv, cwd: gitRepo.dir, stagedDir: staged.stagedDir, spawn: mock.spawn }),
    );
  }

  // 2) Staged mutations: missing target, bad gzip, wrong size, swapped target, bad sig, symlink, invalid Ed25519 sig.
  const mutations = [
    root => rmSync(join(root, "main-desktop-Linux-amd64"), { recursive: true, force: true }),
    (_root, arcs) => writeFileSync(arcs.get("darwin-arm64").archivePath, Buffer.from("not gzip data")),
    (_root, arcs) => {
      const m = { ...arcs.get("darwin-arm64").manifest, size: 999999 };
      writeFileSync(arcs.get("darwin-arm64").manifestPath, JSON.stringify(m));
    },
    (_root, arcs) => {
      const m = { ...arcs.get("darwin-arm64").manifest, url: arcs.get("linux-amd64").manifest.url };
      writeFileSync(arcs.get("darwin-arm64").manifestPath, JSON.stringify(m));
    },
    (_root, arcs) => {
      const m = { ...arcs.get("linux-amd64").manifest, signature2: "not-64-bytes" };
      writeFileSync(arcs.get("linux-amd64").manifestPath, JSON.stringify(m));
    },
    (_root, arcs) => {
      const m = { ...arcs.get("linux-amd64").manifest, signature2: Buffer.alloc(64, 99).toString("base64") };
      writeFileSync(arcs.get("linux-amd64").manifestPath, JSON.stringify(m));
    },
    (_root, arcs) => {
      const p = arcs.get("darwin-arm64").archivePath;
      const real = p + ".real";
      writeFileSync(real, readFileSync(p));
      rmSync(p);
      symlinkSync(real, p);
    },
  ];
  for (const mutate of mutations) {
    const staged = stageMainBuild(t, { version: ver, sha, keypair: kp, mutate });
    await assert.rejects(
      publishDesktop({
        env: { VERSION: ver, GITHUB_SHA: sha, MYGO_UPDATER_PUBLIC_KEY: kp.publicKeyBase64 },
        cwd: gitRepo.dir,
        stagedDir: staged.stagedDir,
        spawn: mock.spawn,
      }),
    );
  }
  assert.equal(mock.calls.length, 0, "all input validation failures must abort before contacting R2");

  // 3) Non-10007 R2 get error must abort without bootstrapping.
  const goodStaged = stageMainBuild(t, { version: ver, sha, keypair: kp });
  const errMock = makeMockEnv({
    cfInterceptor: args => args[2] === "get" ? { status: 1, stderr: "403 Forbidden" } : null,
  });
  await assert.rejects(
    publishDesktop({
      env: { VERSION: ver, GITHUB_SHA: sha },
      cwd: gitRepo.dir,
      stagedDir: goodStaged.stagedDir,
      spawn: errMock.spawn,
    }),
    /403 Forbidden/,
  );
  assert.equal(errMock.objects.size, 0);

  // 4) Upload failure on second archive leaves desktop/main/index.json untouched.
  const partialMock = makeMockEnv({
    cfInterceptor: args => args[2] === "put" && args[3].includes("linux-amd64")
      ? { status: 1, stderr: "upload timeout" } : null,
  });
  await assert.rejects(
    publishDesktop({
      env: { VERSION: ver, GITHUB_SHA: sha },
      cwd: gitRepo.dir,
      stagedDir: goodStaged.stagedDir,
      spawn: partialMock.spawn,
    }),
    /upload timeout/,
  );
  assert.ok(!partialMock.objects.has(DESKTOP_INDEX_KEY), "index must never switch when archive upload fails");
});

test("out-of-order jobs cannot roll back, duplicate runs are idempotent, and conflicting rebuilds fail", async t => {
  const gitRepo = makeGitRepo(t, ["commit 1", "commit 2"]);
  const [sha1, sha2] = gitRepo.shas;
  const ver1 = `v2.8.2-main.763.g${sha1.slice(0, 8)}`;
  const ver2 = `v2.8.2-main.764.g${sha2.slice(0, 8)}`;

  const staged1 = stageMainBuild(t, { version: ver1, sha: sha1 });
  const staged2 = stageMainBuild(t, { version: ver2, sha: sha2 });
  const mock = makeMockEnv();

  // Newer build publishes first.
  const pub2 = await publishDesktop({
    env: { VERSION: ver2, GITHUB_SHA: sha2 },
    cwd: gitRepo.dir,
    stagedDir: staged2.stagedDir,
    spawn: mock.spawn,
    now: atDays(10),
  });
  assert.equal(pub2.action, "published");

  // Older build arrives late -> skipped cleanly, 0 puts, 0 purges, current stays ver2.
  mock.calls.length = 0;
  mock.purges.length = 0;
  const stale = await publishDesktop({
    env: { VERSION: ver1, GITHUB_SHA: sha1 },
    cwd: gitRepo.dir,
    stagedDir: staged1.stagedDir,
    spawn: mock.spawn,
    now: atDays(10),
  });
  assert.equal(stale.action, "skipped-stale");
  assert.deepEqual(mock.calls, [["get", DESKTOP_INDEX_KEY]]);
  assert.equal(mock.purges.length, 0);
  assert.equal(mock.readIndex().current.version, ver2.slice(1));

  // Retry after the index PUT must refresh caches without rewriting the archives.
  mock.calls.length = 0;
  const dup = await publishDesktop({
    env: { VERSION: ver2, GITHUB_SHA: sha2 },
    cwd: gitRepo.dir,
    stagedDir: staged2.stagedDir,
    spawn: mock.spawn,
    now: atDays(10),
  });
  assert.equal(dup.action, "noop");
  assert.deepEqual(mock.calls.map(([action]) => action), ["get", "purge"]);
  assert.ok(mock.purges.includes("https://amdl.dev/updates/desktop/main/update-linux-amd64.json"));

  // A release may finish after a newer commit whose snapshot used the
  // previous tag. A higher version must not move Main back in git history.
  const late = `v2.8.2-rc.1.main.763.g${sha1.slice(0, 8)}`;
  const older = stageMainBuild(t, { version: late, sha: sha1 });
  mock.calls.length = 0;
  const outdated = await publishDesktop({
    env: { VERSION: late, GITHUB_SHA: sha1 },
    cwd: gitRepo.dir,
    stagedDir: older.stagedDir,
    spawn: mock.spawn,
  });
  assert.equal(outdated.action, "skipped-stale");
  assert.deepEqual(mock.calls, [["get", DESKTOP_INDEX_KEY]]);
  assert.equal(mock.readIndex().current.sha, sha2);

  // Same version+SHA with mutated archive bytes/size -> rejected before touching R2.
  const conflicting = stageMainBuild(t, { version: ver2, sha: sha2, patch: "different-bytes" });
  mock.calls.length = 0;
  await assert.rejects(
    publishDesktop({
      env: { VERSION: ver2, GITHUB_SHA: sha2 },
      cwd: gitRepo.dir,
      stagedDir: conflicting.stagedDir,
      spawn: mock.spawn,
      now: atDays(10),
    }),
    /already published with different/i,
  );
  assert.deepEqual(mock.calls, [["get", DESKTOP_INDEX_KEY]]);
});

test("RELEASE=true references GH Release manifests without staged dir or uploads, enforces same-origin paths, and handles mixed transitions", async t => {
  const gitRepo = makeGitRepo(t, ["pre-rc commit", "rc1 commit", "post-rc commit", "stable commit", "post-stable commit"]);
  const [sha0, shaRc1, shaPostRc, shaStable, shaPostStable] = gitRepo.shas;
  const repo = "AMDL-Web/apple-music-downloader";
  const sig = n => Buffer.alloc(64, n).toString("base64");

  const makeReleaseManifest = (tag, target, overrides = {}) => {
    const v = tag.slice(1);
    return {
      version: v,
      date: "2026-12-27T12:00:00Z",
      url: `https://github.com/${repo}/releases/download/${tag}/amdl-desktop-${v}-${target}.tar.gz`,
      size: 2048,
      signature: sig(5),
      signature2: sig(6),
      notes: `<!-- amdl-release: {"schema":1,"version":"${tag}","level":"standard","auto_install":true} -->\n## Release ${tag}`,
      changelog: [{ version: "2.8.1", notes: "Prior notes" }],
      ...overrides,
    };
  };

  const ghReleases = new Map([
    [`${repo}@v2.8.2-rc.1`, {
      "update-darwin-arm64.json": makeReleaseManifest("v2.8.2-rc.1", "darwin-arm64"),
      "update-linux-amd64.json": makeReleaseManifest("v2.8.2-rc.1", "linux-amd64"),
    }],
    [`${repo}@v2.8.2`, {
      "update-darwin-arm64.json": makeReleaseManifest("v2.8.2", "darwin-arm64", {
        deltas: [{
          from: "2.8.1",
          url: `https://github.com/${repo}/releases/download/v2.8.2/amdl-desktop-2.8.1-to-2.8.2-darwin-arm64.delta`,
          size: 512,
          signature: sig(7),
          signature2: sig(8),
        }],
      }),
      "update-linux-amd64.json": makeReleaseManifest("v2.8.2", "linux-amd64"),
    }],
    // Malicious / untrusted URLs in release manifests must be rejected.
    [`${repo}@v2.9.0-rc.1`, {
      "update-darwin-arm64.json": makeReleaseManifest("v2.9.0-rc.1", "darwin-arm64", {
        url: "https://evil.example/amdl-desktop-2.9.0-rc.1-darwin-arm64.tar.gz",
      }),
      "update-linux-amd64.json": makeReleaseManifest("v2.9.0-rc.1", "linux-amd64"),
    }],
    [`${repo}@v2.9.0-rc.2`, {
      "update-darwin-arm64.json": makeReleaseManifest("v2.9.0-rc.2", "darwin-arm64", {
        deltas: [{
          from: "2.8.2",
          url: `https://github.com/other/repo/releases/download/v2.9.0-rc.2/bad.delta`,
          size: 100,
          signature: sig(7),
          signature2: sig(8),
        }],
      }),
      "update-linux-amd64.json": makeReleaseManifest("v2.9.0-rc.2", "linux-amd64"),
    }],
    [`${repo}@v2.9.0-rc.3`, {
      "update-darwin-arm64.json": makeReleaseManifest("v2.9.0-rc.3", "darwin-arm64", {
        url: `https://github.com/${repo}/releases/download/v2.9.0-rc.3/amdl-desktop-2.9.0-rc.3-darwin-arm64.tar.gz?token=leak`,
      }),
      "update-linux-amd64.json": makeReleaseManifest("v2.9.0-rc.3", "linux-amd64"),
    }],
  ]);
  const mock = makeMockEnv({ ghReleases });

  // Step 1: Normal main v2.8.2-main.763
  const vMain0 = `v2.8.2-main.763.g${sha0.slice(0, 8)}`;
  const st0 = stageMainBuild(t, { version: vMain0, sha: sha0 });
  await publishDesktop({
    env: { VERSION: vMain0, GITHUB_SHA: sha0, GITHUB_REPOSITORY: repo },
    cwd: gitRepo.dir,
    stagedDir: st0.stagedDir,
    spawn: mock.spawn,
    now: atDays(1),
  });

  // Step 2: RELEASE=true v2.8.2-rc.1 (NO staged dir, NO archive uploads, single index put!)
  mock.calls.length = 0;
  const rc1 = await publishDesktop({
    env: { VERSION: "v2.8.2-rc.1", GITHUB_SHA: shaRc1, GITHUB_REPOSITORY: repo, RELEASE: "true" },
    cwd: gitRepo.dir,
    stagedDir: join(gitRepo.dir, "does-not-exist"),
    spawn: mock.spawn,
    now: atDays(2),
  });
  assert.equal(rc1.action, "published");
  assert.equal(rc1.kind, "release");
  const rcPuts = mock.calls.filter(([a]) => a === "put").map(([, k]) => k);
  assert.deepEqual(rcPuts, [DESKTOP_INDEX_KEY], "RELEASE=true must not upload archives");
  assert.match(mock.readIndex().current.manifests["darwin-arm64"].notes, /Release v2\.8\.2-rc\.1/);

  // Step 3: Post-RC main v2.8.2-rc.1.main.766 advances past v2.8.2-rc.1 and diffs commits since shaRc1.
  const vMainPostRc = `v2.8.2-rc.1.main.766.g${shaPostRc.slice(0, 8)}`;
  // This descendant started building before rc.1 was published. Its signature
  // binds its old version, so only a rebuild can safely advance the feed.
  const early = `v2.8.2-main.766.g${shaPostRc.slice(0, 8)}`;
  const oldBuild = stageMainBuild(t, { version: early, sha: shaPostRc });
  mock.calls.length = 0;
  const collision = await publishDesktop({
    env: { VERSION: early, GITHUB_SHA: shaPostRc, GITHUB_REPOSITORY: repo },
    cwd: gitRepo.dir, stagedDir: oldBuild.stagedDir, spawn: mock.spawn,
  });
  assert.equal(collision.action, "rebuild");
  assert.equal(collision.version, vMainPostRc);
  assert.deepEqual(mock.calls, [["get", DESKTOP_INDEX_KEY]]);
  const stPostRc = stageMainBuild(t, { version: vMainPostRc, sha: shaPostRc });
  await publishDesktop({
    env: { VERSION: vMainPostRc, GITHUB_SHA: shaPostRc, GITHUB_REPOSITORY: repo },
    cwd: gitRepo.dir,
    stagedDir: stPostRc.stagedDir,
    spawn: mock.spawn,
    now: atDays(3),
  });
  assert.match(mock.readIndex().current.manifests["linux-amd64"].notes, /post-rc commit/);
  assert.doesNotMatch(mock.readIndex().current.manifests["linux-amd64"].notes, /pre-rc commit/);

  // Late v2.8.2-rc.1 cannot roll back v2.8.2-rc.1.main.766!
  mock.calls.length = 0;
  const staleRc = await publishDesktop({
    env: { VERSION: "v2.8.2-rc.1", GITHUB_SHA: shaRc1, GITHUB_REPOSITORY: repo, RELEASE: "true" },
    cwd: gitRepo.dir,
    spawn: mock.spawn,
    now: atDays(3),
  });
  assert.equal(staleRc.action, "skipped-stale");
  assert.equal(mock.calls.filter(([a]) => a === "put").length, 0);

  // Step 4: RELEASE=true v2.8.2 stable supersedes post-RC main and preserves deltas.
  await publishDesktop({
    env: { VERSION: "v2.8.2", GITHUB_SHA: shaStable, GITHUB_REPOSITORY: repo, RELEASE: "true" },
    cwd: gitRepo.dir,
    spawn: mock.spawn,
    now: atDays(4),
  });
  assert.equal(mock.readIndex().current.version, "2.8.2");
  assert.equal(mock.readIndex().current.manifests["darwin-arm64"].deltas.length, 1);

  // Step 5: Post-stable main v2.8.3-main.770 supersedes v2.8.2.
  const vMainPostStable = `v2.8.3-main.770.g${shaPostStable.slice(0, 8)}`;
  const stPostStable = stageMainBuild(t, { version: vMainPostStable, sha: shaPostStable });
  await publishDesktop({
    env: { VERSION: vMainPostStable, GITHUB_SHA: shaPostStable, GITHUB_REPOSITORY: repo },
    cwd: gitRepo.dir,
    stagedDir: stPostStable.stagedDir,
    spawn: mock.spawn,
    now: atDays(5),
  });
  assert.equal(mock.readIndex().current.version, vMainPostStable.slice(1));

  // Step 6: Untrusted release manifest URLs are rejected before touching R2.
  for (const badTag of ["v2.9.0-rc.1", "v2.9.0-rc.2", "v2.9.0-rc.3"]) {
    mock.calls.length = 0;
    await assert.rejects(
      publishDesktop({
        env: { VERSION: badTag, GITHUB_SHA: shaPostStable, GITHUB_REPOSITORY: repo, RELEASE: "true" },
        cwd: gitRepo.dir,
        spawn: mock.spawn,
        now: atDays(6),
      }),
      /trusted|origin|url/i,
      `expected ${badTag} to fail trusted path validation`,
    );
    assert.equal(mock.calls.filter(([a]) => a === "put").length, 0);
  }
});

test("7-day retention preserves active builds indefinitely, keeps retired builds for full 7 days, and retries partial deletes", async t => {
  const gitRepo = makeGitRepo(t, ["c1", "c2", "c3", "c4"]);
  const [sha1, sha2, sha3, sha4] = gitRepo.shas;
  const v1 = `v2.8.2-main.1.g${sha1.slice(0, 8)}`;
  const v2 = `v2.8.2-main.2.g${sha2.slice(0, 8)}`;
  const v3 = `v2.8.2-main.3.g${sha3.slice(0, 8)}`;
  const v4 = `v2.8.2-main.4.g${sha4.slice(0, 8)}`;

  const st1 = stageMainBuild(t, { version: v1, sha: sha1 });
  const st2 = stageMainBuild(t, { version: v2, sha: sha2 });
  const st3 = stageMainBuild(t, { version: v3, sha: sha3 });
  const st4 = stageMainBuild(t, { version: v4, sha: sha4 });

  const mock = makeMockEnv();
  // Publish v1 on day 1.
  await publishDesktop({ env: { VERSION: v1, GITHUB_SHA: sha1 }, cwd: gitRepo.dir, stagedDir: st1.stagedDir, spawn: mock.spawn, now: atDays(1) });

  // Even 30 days later, explicit cleanup MUST NOT delete v1 because v1 is still active!
  await assert.rejects(runDesktopCLI(["cleanup", "--apply"], { spawn: mock.spawn }), /Usage/);
  const dryStillActive = await runDesktopCLI(["cleanup"], { spawn: mock.spawn, now: atDays(31) });
  assert.deepEqual(dryStillActive.deletedVersions, []);
  assert.ok([...mock.objects.keys()].some(k => k.startsWith(`desktop/builds/${sha1}/`)));

  // Publish v2 on day 31 -> v1 is now retired at day 31 (still kept for 7 days until day 38!).
  await publishDesktop({ env: { VERSION: v2, GITHUB_SHA: sha2 }, cwd: gitRepo.dir, stagedDir: st2.stagedDir, spawn: mock.spawn, now: atDays(31) });
  assert.ok([...mock.objects.keys()].some(k => k.startsWith(`desktop/builds/${sha1}/`)));

  // At day 38 minus 1ms, v1 is STILL inside the 7-day grace period -> kept!
  await publishDesktop({
    env: { VERSION: v3, GITHUB_SHA: sha3 },
    cwd: gitRepo.dir,
    stagedDir: st3.stagedDir,
    spawn: mock.spawn,
    now: new Date(+atDays(38) - 1),
  });
  assert.ok([...mock.objects.keys()].some(k => k.startsWith(`desktop/builds/${sha1}/`)));
  assert.equal(mock.readIndex().builds.length, 3);

  // At day 38 exact, simulate partial deletion failure on v1's linux archive: v1 stays tracked in index for retry.
  let failOnce = true;
  const retrySpawn = (bin, args, opts) => {
    if (bin === "cf" && args[2] === "delete" && args[3].includes("linux-amd64") && failOnce) {
      failOnce = false;
      return { status: 1, stderr: "transient delete error" };
    }
    return mock.spawn(bin, args, opts);
  };
  await assert.rejects(
    publishDesktop({ env: { VERSION: v3, GITHUB_SHA: sha3 }, cwd: gitRepo.dir,
      stagedDir: st3.stagedDir, spawn: retrySpawn, now: atDays(38) }),
    /transient delete error/,
  );
  assert.equal(mock.readIndex().builds.length, 3, "partial delete must keep entry in index for retry");

  // Publishing v4 on day 38 retries cleanup: deletes v1, keeps v2 (retired day 38-1ms) & v3 (retired day 38) & active v4!
  mock.purges.length = 0;
  const res4 = await publishDesktop({
    env: { VERSION: v4, GITHUB_SHA: sha4 },
    cwd: gitRepo.dir,
    stagedDir: st4.stagedDir,
    spawn: mock.spawn,
    now: atDays(38),
  });
  assert.deepEqual(res4.prunedVersions, [v1.slice(1)]);
  assert.ok(![...mock.objects.keys()].some(k => k.startsWith(`desktop/builds/${sha1}/`)));
  assert.ok([...mock.objects.keys()].some(k => k.startsWith(`desktop/builds/${sha2}/`)));
  assert.ok([...mock.objects.keys()].some(k => k.startsWith(`desktop/builds/${sha3}/`)));
  assert.ok([...mock.objects.keys()].some(k => k.startsWith(`desktop/builds/${sha4}/`)));
  assert.ok(mock.purges.some(u => u.includes(`desktop/builds/${sha1}/`)));
  assert.equal(mock.readIndex().builds.length, 3);
});

test("RELEASE=true falls back to HTTPS when gh binary is unavailable", async t => {
  const gitRepo = makeGitRepo(t, ["release commit"]);
  const sha = gitRepo.shas[0];
  const repo = "AMDL-Web/apple-music-downloader";
  const tag = "v2.8.2";
  const sig = n => Buffer.alloc(64, n).toString("base64");
  const mock = makeMockEnv();

  const spawnWithoutGh = (bin, args, opts) => {
    if (bin === "gh") {
      const err = new Error("spawn gh ENOENT");
      err.code = "ENOENT";
      return { error: err, status: null };
    }
    return mock.spawn(bin, args, opts);
  };
  const fetched = [];
  const fetchFn = async url => {
    fetched.push(url);
    const m = /update-(darwin-arm64|linux-amd64)\.json$/.exec(url);
    assert.ok(m, `unexpected URL: ${url}`);
    const target = m[1];
    return Response.json({
      version: "2.8.2",
      date: "2026-12-27T12:00:00Z",
      url: `https://github.com/${repo}/releases/download/${tag}/amdl-desktop-2.8.2-${target}.tar.gz`,
      size: 4096,
      signature: sig(1),
      signature2: sig(2),
      notes: "HTTPS release notes",
    });
  };

  const res = await publishDesktop({
    env: { VERSION: tag, GITHUB_SHA: sha, GITHUB_REPOSITORY: repo, RELEASE: "true" },
    cwd: gitRepo.dir,
    spawn: spawnWithoutGh,
    fetchFn,
    now: atDays(10),
  });
  assert.equal(res.action, "published");
  assert.equal(fetched.length, 2);
  assert.equal(mock.readIndex().current.version, "2.8.2");
});

test("commit notes cap at 20 entries and corrupted index entries pointing outside desktop/builds/ are rejected", async t => {
  const commits = Array.from({ length: 25 }, (_, i) => `feat: change #${i + 1}`);
  const gitRepo = makeGitRepo(t, commits);
  const sha1 = gitRepo.shas[0];
  const sha25 = gitRepo.shas[24];
  const v1 = `v2.8.2-main.1.g${sha1.slice(0, 8)}`;
  const v25 = `v2.8.2-main.25.g${sha25.slice(0, 8)}`;
  const st1 = stageMainBuild(t, { version: v1, sha: sha1 });
  const st25 = stageMainBuild(t, { version: v25, sha: sha25 });
  const mock = makeMockEnv();

  await publishDesktop({ env: { VERSION: v1, GITHUB_SHA: sha1 }, cwd: gitRepo.dir, stagedDir: st1.stagedDir, spawn: mock.spawn, now: atDays(1) });
  await publishDesktop({ env: { VERSION: v25, GITHUB_SHA: sha25 }, cwd: gitRepo.dir, stagedDir: st25.stagedDir, spawn: mock.spawn, now: atDays(2) });
  const notes = mock.readIndex().current.manifests["darwin-arm64"].notes;
  assert.match(notes, /feat: change #25/);
  assert.match(notes, /\.\.\. and 4 more commits/);

  // Corrupted index pointing into Web Demo v1/ must be rejected before any delete.
  const corrupted = mock.readIndex();
  corrupted.builds[0].files = ["v1/index.json"];
  mock.objects.set(DESKTOP_INDEX_KEY, Buffer.from(JSON.stringify(corrupted)));
  mock.calls.length = 0;
  await assert.rejects(
    runDesktopCLI(["cleanup"], { spawn: mock.spawn, now: atDays(20) }),
    /Invalid desktop index/,
  );
  assert.deepEqual(mock.calls, [["get", DESKTOP_INDEX_KEY]]);
});

test("CLI entry point runs from repo root using staged/ and PATH cf without touching production", t => {
  const gitRepo = makeGitRepo(t, ["feat: cli smoke"]);
  const sha = gitRepo.shas[0];
  const version = `v2.8.2-main.42.g${sha.slice(0, 8)}`;

  // Populate <repo>/staged/desktop-{macOS-arm64,Linux-amd64}/{packages,manifests}.
  const staged = stageMainBuild(t, { version, sha });
  const repoStaged = join(gitRepo.dir, "staged");
  mkdirSync(repoStaged, { recursive: true });
  for (const sub of ["main-desktop-macOS-arm64", "main-desktop-Linux-amd64"]) {
    const res = spawnSync("cp", ["-r", join(staged.stagedDir, sub), join(repoStaged, sub)], { encoding: "utf8" });
    assert.equal(res.status, 0);
  }

  // Stub cf executable backed by local filesystem directory.
  const fakeBin = mkdtempSync(join(tmpdir(), "amdl-fake-cf-"));
  const storeDir = join(fakeBin, "r2");
  const logFile = join(fakeBin, "cf.log");
  mkdirSync(storeDir, { recursive: true });
  t.after(() => rmSync(fakeBin, { recursive: true, force: true }));

  const cfScript = `#!/usr/bin/env node
const fs = require("node:fs");
const path = require("node:path");
const args = process.argv.slice(2);
const store = ${JSON.stringify(storeDir)};
const logFile = ${JSON.stringify(logFile)};
fs.appendFileSync(logFile, JSON.stringify(args) + "\\n");
if (args[0] === "cache" && args[1] === "purge") {
  process.stdout.write('{"id":"zone"}');
  process.exit(0);
}
const action = args[2];
const key = args[3];
const target = path.join(store, key.replace(/\\//g, "__"));
if (action === "get") {
  if (!fs.existsSync(target)) {
    process.stderr.write(JSON.stringify({ error: { kind: "api", status: 404, errors: [{ code: 10007 }] } }));
    process.exit(1);
  }
  process.stdout.write(fs.readFileSync(target));
  process.exit(0);
}
if (action === "put") {
  const fileIdx = args.indexOf("--file");
  fs.copyFileSync(args[fileIdx + 1], target);
  process.exit(0);
}
if (action === "delete") {
  fs.rmSync(target, { force: true });
  process.exit(0);
}
process.exit(1);
`;
  const cfPath = join(fakeBin, "cf");
  writeFileSync(cfPath, cfScript);
  chmodSync(cfPath, 0o755);

  const scriptPath = resolve(fileURLToPath(new URL("./publish-desktop.mjs", import.meta.url)));
  const runCli = spawnSync(process.execPath, [scriptPath], {
    cwd: gitRepo.dir,
    encoding: "utf8",
    env: {
      ...process.env,
      PATH: `${fakeBin}:${process.env.PATH || ""}`,
      VERSION: version,
      GITHUB_SHA: sha,
      GITHUB_REPOSITORY: "AMDL-Web/apple-music-downloader",
    },
  });
  assert.equal(runCli.status, 0, `CLI failed: ${runCli.stderr}`);
  const summary = JSON.parse(runCli.stdout);
  assert.equal(summary.action, "published");
  assert.equal(summary.version, version.slice(1));
  assert.equal(summary.uploadedKeys.length, 2);

  const idxRaw = readFileSync(join(storeDir, DESKTOP_INDEX_KEY.replace(/\//g, "__")), "utf8");
  const idx = JSON.parse(idxRaw);
  assert.equal(idx.current.version, version.slice(1));
  assert.equal(idx.current.sha, sha);
  assert.equal(idx.current.revision, 1);
  assert.equal(idx.current.manifests["darwin-arm64"].revision, 1);
  assert.equal(idx.current.manifests["darwin-arm64"].commit, sha);
});

test("publishDesktopChannels builds per-target Stable/RC/Main index with linear first-parent revisions and off-spine detection", async t => {
  const kp = makeEd25519Keypair();
  const gitRepo = makeGitRepo(t, [
    "chore: v2.8.0 base",
    "fix: v2.8.1 release",
    "feat: v2.8.2-rc.1 preview",
    "fix: v2.8.1-rc.2 out-of-order rc",
    "feat: latest main commit",
  ]);
  const [sha0, sha1, sha2, sha3, sha4] = gitRepo.shas;
  const tag = (name, ref) => gitRepo.git(["-c", "tag.gpgSign=false", "-c", "tag.forceSignAnnotated=false", "tag", name, ref]);
  tag("v2.8.0", sha0);
  tag("v2.8.1", sha1);
  tag("v2.8.2-rc.1", sha2);
  tag("v2.8.1-rc.2", sha3);

  // Create a diverged hotfix tag off v2.8.1 (not on main's first-parent spine).
  gitRepo.git(["checkout", "-b", "hotfix-2.8.1", sha1]);
  writeFileSync(join(gitRepo.dir, "hotfix.txt"), "side branch\n");
  gitRepo.git(["add", "hotfix.txt"]);
  gitRepo.git(["-c", "commit.gpgsign=false", "commit", "-m", "fix: hotfix off main"]);
  const hotfixSha = gitRepo.git(["rev-parse", "HEAD"]);
  tag("v2.8.1-hotfix.1", hotfixSha);
  gitRepo.git(["checkout", "main"]);

  // Publish a Main snapshot first so desktop/main/index.json exists in R2.
  const mainVer = `v2.8.2-rc.1.main.5.g${sha4.slice(0, 8)}`;
  const staged = stageMainBuild(t, { version: mainVer, sha: sha4, keypair: kp });
  const mock = makeMockEnv();
  const instance = loadInstanceConfig({ profile: "demo" });
  const pubRes = await publishDesktop({
    env: {
      VERSION: mainVer,
      GITHUB_SHA: sha4,
      GITHUB_REPOSITORY: "AMDL-Web/apple-music-downloader",
      MYGO_UPDATER_PUBLIC_KEY: kp.publicKeyBase64,
    },
    cwd: gitRepo.dir,
    stagedDir: staged.stagedDir,
    instance,
    spawn: mock.spawn,
    now: atDays(10),
  });
  assert.equal(pubRes.action, "published");

  const asset = (tag, name) => ({
    name,
    browser_download_url: `https://github.com/AMDL-Web/apple-music-downloader/releases/download/${tag}/${name}`,
  });
  const releases = [
    {
      tag_name: "v2.8.1",
      prerelease: false,
      draft: false,
      published_at: "2026-12-27T05:00:00Z",
      html_url: "https://github.com/AMDL-Web/apple-music-downloader/releases/tag/v2.8.1",
      assets: [
        asset("v2.8.1", "update-darwin-arm64.json"),
        asset("v2.8.1", "amdl-desktop-2.8.1-arm64.dmg"),
        asset("v2.8.1", "update-darwin-amd64.json"),
        asset("v2.8.1", "amdl-desktop-2.8.1-amd64.dmg"),
        asset("v2.8.1", "update-linux-amd64.json"),
        asset("v2.8.1", "amdl-desktop_2.8.1_amd64.deb"),
        asset("v2.8.1", "amdl-desktop-2.8.1-linux-amd64.tar.gz"),
      ],
    },
    {
      tag_name: "v2.8.2-rc.1",
      prerelease: true,
      draft: false,
      published_at: "2026-12-27T15:00:00Z",
      assets: [
        asset("v2.8.2-rc.1", "update-darwin-arm64.json"),
        asset("v2.8.2-rc.1", "update-darwin-amd64.json"),
      ],
    },
    {
      tag_name: "v2.8.1-rc.2",
      prerelease: true,
      draft: false,
      published_at: "2026-12-28T04:00:00Z",
      assets: [
        asset("v2.8.1-rc.2", "update-darwin-arm64.json"),
        asset("v2.8.1-rc.2", "update-linux-amd64.json"),
        asset("v2.8.1-rc.2", "amdl-desktop_2.8.1-rc.2_amd64.deb"),
      ],
    },
    {
      tag_name: "v2.8.1-hotfix.1",
      prerelease: true,
      draft: false,
      published_at: "2026-12-26T00:00:00Z",
      assets: [asset("v2.8.1-hotfix.1", "update-windows-arm64.json")],
    },
  ];

  const chanRes = await publishDesktopChannels({
    env: { GITHUB_REPOSITORY: "AMDL-Web/apple-music-downloader" },
    cwd: gitRepo.dir,
    instance,
    spawn: mock.spawn,
    releases,
    now: atDays(11),
  });
  assert.equal(chanRes.action, "published-channels");
  assert.ok(mock.purges.includes("https://amdl.dev/updates/desktop/channels.json"));
  assert.ok(mock.purges.includes("https://amdl.dev/_desktop/channels.json"));

  const channels = JSON.parse(mock.objects.get(DESKTOP_CHANNELS_KEY).toString("utf8"));
  assert.equal(channels.schema, 1);

  // darwin-arm64: v2.8.1 (rev 2), out-of-order RC v2.8.1-rc.2 (rev 4), Main (rev 5).
  assert.equal(channels.targets["darwin-arm64"].stable.version, "2.8.1");
  assert.equal(channels.targets["darwin-arm64"].stable.revision, 2);
  assert.equal(channels.targets["darwin-arm64"].stable.linear, true);
  assert.equal(channels.targets["darwin-arm64"].rc.version, "2.8.1-rc.2");
  assert.equal(channels.targets["darwin-arm64"].rc.revision, 4);
  assert.equal(channels.targets["darwin-arm64"].rc.linear, true);
  assert.equal(channels.targets["darwin-arm64"].main.version, mainVer.slice(1));
  assert.equal(channels.targets["darwin-arm64"].main.revision, 5);
  assert.equal(channels.targets["darwin-arm64"].main.linear, true);

  // darwin-amd64: v2.8.1-rc.2 omitted darwin-amd64, so darwin-amd64 gets v2.8.2-rc.1 (rev 3) and no main.
  assert.equal(channels.targets["darwin-amd64"].rc.version, "2.8.2-rc.1");
  assert.equal(channels.targets["darwin-amd64"].rc.revision, 3);
  assert.equal(channels.targets["darwin-amd64"].main, undefined);

  // linux-amd64 downloadURL prefers .deb over .tar.gz.
  assert.match(channels.targets["linux-amd64"].stable.downloadURL, /\.deb$/);

  // Off-main hotfix branch is explicitly marked linear: false with no main revision number.
  assert.equal(channels.targets["windows-arm64"].rc.version, "2.8.1-hotfix.1");
  assert.equal(channels.targets["windows-arm64"].rc.linear, false);
  assert.equal(channels.targets["windows-arm64"].rc.revision, undefined);
  assert.equal(channels.revisions["2.8.1-hotfix.1"].linear, false);
  assert.equal(channels.revisions["2.8.1"].revision, 2);

  // Smoke-check direct builder helper too.
  const direct = buildDesktopChannelsIndex({ spawn: mock.spawn, cwd: gitRepo.dir, releases, mainIndex: null, now: atDays(11) });
  assert.equal(direct.targets["darwin-arm64"].main, undefined);
  assert.equal(direct.targets["darwin-arm64"].rc.version, "2.8.1-rc.2");
});
