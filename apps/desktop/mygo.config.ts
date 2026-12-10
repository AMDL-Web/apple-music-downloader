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

const macosSigningIdentity = process.env.MACOS_SIGNING_IDENTITY?.trim() || "";
const macosNotaryProfile = process.env.MACOS_NOTARY_PROFILE?.trim() || "";
const macosNotaryKeychain = process.env.NOTARY_KEYCHAIN?.trim() || "";
const macosConfig = {
  ...(macosSigningIdentity ? { signingIdentity: macosSigningIdentity } : {}),
  ...(macosNotaryProfile
    ? {
        notarize: {
          keychainProfile: macosNotaryProfile,
          ...(macosNotaryKeychain ? { keychain: macosNotaryKeychain } : {}),
        },
      }
    : {}),
};

export default {
  name: "AMDL",
  // The packages' file names: apart from the amdl command line's release
  // archives, and the Linux executable never shadows the amdl command.
  slug: "amdl-desktop",
  // macOS keys the app's permissions and window state on it: keep it.
  identifier: "me.lyjw.amdl",
  // The Makefile sets it from VERSION, without the leading v.
  version: process.env.DESKTOP_VERSION || "0.0.0",
  icon: "icon.png",
  out: "build",
  i18n: {
    dir: "locales",
    source: "en",
  },
  ...(updaterPublicKey
    ? {
        updates: {
          publicKey: updaterPublicKey,
          github: "AMDL-Web/apple-music-downloader",
        },
      }
    : {}),
  ...(Object.keys(macosConfig).length > 0 ? { macos: macosConfig } : {}),
  linux: {
    comment: "Download music from Apple Music",
    categories: ["AudioVideo", "Audio"],
    // Native UI only: the package needs GTK, not WebKitGTK.
    webview: false,
  },
  windows: {
    // %LOCALAPPDATA%\Programs\AMDL would be the command line's own
    // Programs\amdl, as Windows ignores case: its installer would replace
    // amdl.exe and its uninstaller remove the folder.
    installDirName: "AMDL Desktop",
  },
};
