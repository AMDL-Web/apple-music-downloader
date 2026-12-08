// How MyGo's CLI packages the desktop app (`make desktop`, `make desktop-web`).
// The fields are MyGo's: https://github.com/egoist/mygo/blob/main/docs/configuration.md
//
// Signed auto-updates (`mygo.Updater`) activate when MYGO_UPDATER_PUBLIC_KEY
// or MYGO_UPDATER_PRIVATE_KEY is set: the Ed25519 private key holds the 32-byte
// public key in its last 32 bytes, so CI only needs MYGO_UPDATER_PRIVATE_KEY.
const updaterPublicKey = (() => {
  const pub = process.env.MYGO_UPDATER_PUBLIC_KEY?.trim();
  if (pub) return pub;
  const priv = process.env.MYGO_UPDATER_PRIVATE_KEY?.trim();
  if (!priv) return "";
  const raw = Buffer.from(priv, "base64");
  return raw.length === 64 ? raw.subarray(32).toString("base64") : "";
})();

export default {
  name: "AMDL Hiro",
  // Isolated local-private Hiro test build; never shadows production AMDL.app.
  slug: "amdl-hiro",
  identifier: "me.lyjw.amdl.hiro",
  version: process.env.DESKTOP_VERSION || "2.4.0-hiro",
  icon: "icon.png",
  out: "build",
  i18n: {
    dir: "locales",
    source: "en",
  },
  linux: {
    comment: "Download music from Apple Music (Hiro pure-Go test build)",
    categories: ["AudioVideo", "Audio"],
    // Native UI only: the package needs GTK, not WebKitGTK.
    webview: false,
  },
  windows: {
    installDirName: "AMDL Hiro",
  },
};
