# AMDL Homebrew tap

```sh
brew install amdl-web/tap/amdl
```

`Formula/amdl.rb` installs the standalone pure-Go `amdl` binary from a release of
[AMDL-Web/apple-music-downloader](https://github.com/AMDL-Web/apple-music-downloader).
The release workflow there writes it for every release;
change `deploy/packaging/amdl.rb.tmpl` in that repository, not the formula here.

Setup, Apple ID sign-in and the background service:
[docs/install.md](https://github.com/AMDL-Web/apple-music-downloader/blob/main/docs/install.md).
