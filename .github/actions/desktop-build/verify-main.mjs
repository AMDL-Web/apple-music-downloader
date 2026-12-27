// Verify the signed Linux snapshot before uploading it to the workflow.
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
const archive = process.env.VERIFY_ARCHIVE;
const manifest = process.env.VERIFY_MANIFEST;
const target = process.env.VERIFY_TARGET;
const version = process.env.VERSION.replace(/^v/, "");
const commit = process.env.COMMIT;
const privB64 = (process.env.MYGO_UPDATER_PRIVATE_KEY || "").trim();
const pubB64 = (process.env.MYGO_UPDATER_PUBLIC_KEY || "").trim();
const rawPriv = Buffer.from(privB64, "base64");
if (rawPriv.length !== 64) {
  throw new Error("MYGO_UPDATER_PRIVATE_KEY must decode to 64 bytes");
}
const pubRaw = rawPriv.subarray(32);
if (pubB64 && !Buffer.from(pubB64, "base64").equals(pubRaw)) {
  throw new Error("MYGO_UPDATER_PUBLIC_KEY does not match MYGO_UPDATER_PRIVATE_KEY");
}
const expectedName = `amdl-desktop-${version}-${target}.tar.gz`;
if (path.basename(archive) !== expectedName) {
  throw new Error(`Archive name ${path.basename(archive)} != ${expectedName}`);
}
const bytes = fs.readFileSync(archive);
const meta = JSON.parse(fs.readFileSync(manifest, "utf8"));
const expectedUrl = `https://amdl.dev/updates/desktop/builds/${commit}/${expectedName}`;
if (meta.version !== version || meta.url !== expectedUrl || meta.size !== bytes.length) {
  throw new Error("Manifest metadata mismatch");
}
if (meta.deltas && meta.deltas.length > 0) {
  throw new Error("Unexpected delta updates in main manifest");
}
const digest = crypto.createHash("sha256").update(bytes).digest();
const statement = Buffer.from(
  `mygo-update-file-2\napp me.lyjw.amdl\nkind archive\ntarget ${target}\nversion ${version}\nfrom \nsha256 ${digest.toString("hex")}\n`,
);
const pubKey = crypto.createPublicKey({
  key: Buffer.concat([Buffer.from("302a300506032b6570032100", "hex"), pubRaw]),
  format: "der",
  type: "spki",
});
if (!crypto.verify(null, digest, pubKey, Buffer.from(meta.signature, "base64"))) {
  throw new Error("Invalid manifest signature");
}
if (!crypto.verify(null, statement, pubKey, Buffer.from(meta.signature2, "base64"))) {
  throw new Error("Invalid manifest signature2");
}
