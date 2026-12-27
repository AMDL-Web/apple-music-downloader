// Command build compiles apps/desktop for production browser hosting (/wasm/)
// without Node.js or mygo.config.ts. It produces a content-hashed, gzip-9
// pre-compressed WASM bundle directory (manifest.json, index.html, boot.js,
// boot.css, wasm_exec.js, icon.png, and amdl-desktop.<hash>.wasm.gz) and
// optionally packs a release .tar.gz archive.
//
//	go run ./apps/desktop/web/build -out build/wasm -version v2.6.0
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/SyngUp/amcore-hiro-go/player/audio"
	"github.com/egoist/mygo/wasm"

	"amdl/internal/browsernet"
	"amdl/internal/wasmconsole"
)

//go:embed page
var pageAssets embed.FS

func main() {
	out := flag.String("out", "", "directory to write the WASM bundle into (required)")
	mode := flag.String("mode", "console", "bundle mode: console (remote /wasm/ console) or app (standalone full browser app)")
	wispURL := flag.String("wisp", browsernet.DefaultWispURL, "default Wisp v1 relay URL baked into -mode app")
	archive := flag.String("archive", "", "optional .tar.gz path to package the bundle into")
	version := flag.String("version", "dev", "version stamped into manifest.json and buildinfo")
	commit := flag.String("commit", "", "short commit SHA stamped into manifest.json and buildinfo")
	buildDate := flag.String("build-date", "", "UTC RFC3339 build timestamp stamped into manifest.json and buildinfo")
	extraLDFlags := flag.String("ldflags", "", "additional -ldflags appended after production flags")
	withBrotli := flag.Bool("brotli", false, "also emit a brotli-compressed .wasm.br sibling if brotli CLI is installed")
	flag.Parse()

	if *out == "" || flag.NArg() > 0 || (*mode != "console" && *mode != "app") {
		fmt.Fprintln(os.Stderr, "usage: go run ./apps/desktop/web/build -out <dir> [-mode console|app] [-wisp <url>] [-archive <file.tar.gz>] [-version <ver>] [-commit <sha>] [-build-date <date>] [-ldflags <flags>] [-brotli]")
		os.Exit(2)
	}
	if err := run(*out, *mode, *wispURL, *archive, *version, *commit, *buildDate, *extraLDFlags, *withBrotli); err != nil {
		fmt.Fprintln(os.Stderr, "desktop wasm build:", err)
		os.Exit(1)
	}
}

func run(outDir, mode, wispURL, archivePath, version, commit, buildDate, extraLDFlags string, withBrotli bool) error {
	standaloneApp := mode == "app"
	root, err := goEnv("GOMOD")
	if err != nil {
		return err
	}
	root = filepath.Dir(root)

	if err := verifyOwnedOutputDir(outDir); err != nil {
		return err
	}

	tmpDir, err := os.MkdirTemp("", "amdl-wasm-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	rawWASMPath := filepath.Join(tmpDir, "app.wasm")
	ldflags := strings.Join([]string{
		"-w",
		"-X github.com/egoist/mygo.production=1",
		"-X amdl/internal/buildinfo.Version=" + version,
		"-X amdl/internal/buildinfo.Commit=" + commit,
		"-X amdl/internal/buildinfo.BuildDate=" + buildDate,
	}, " ")
	if extra := strings.TrimSpace(extraLDFlags); extra != "" {
		ldflags += " " + extra
	}

	buildTags := "mygo_nodownload,mygo_noinspector,amdl_wasm_nodemo"
	if standaloneApp {
		buildTags += ",amdl_browser_app"
	}
	compile := func(flags string) ([]byte, error) {
		cmd := exec.Command("go", "build",
			"-trimpath", "-tags", buildTags, "-ldflags", flags,
			"-o", rawWASMPath, "./apps/desktop",
		)
		cmd.Dir = root
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm", "CGO_ENABLED=0")
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("compile apps/desktop for js/wasm: %w", err)
		}
		return os.ReadFile(rawWASMPath)
	}
	linked, err := compile(ldflags)
	if err != nil {
		return err
	}
	// Keep names just long enough to identify UI code. An incompatible
	// linker must still produce the usual stripped, runnable bundle.
	rawWASM, ok := prepareUI(linked)
	if !ok {
		fmt.Fprintln(os.Stderr, "WASM UI preparation unavailable for this link format, using standard build")
		rawWASM, err = compile("-s " + ldflags)
		if err != nil {
			return err
		}
	}
	wasmSum := sha256.Sum256(rawWASM)
	wasmSumHex := hex.EncodeToString(wasmSum[:])
	wasmPrefix := "amdl-desktop"
	if standaloneApp {
		wasmPrefix = "amdl-app"
	}
	wasmFile := wasmPrefix + "." + wasmSumHex[:12] + ".wasm"
	wasmGzipFile := wasmFile + ".gz"

	gzBytes, brBytes, err := compressWASM(rawWASM, withBrotli, "wasm")
	if err != nil {
		return err
	}
	var brFile string
	if withBrotli {
		brFile = wasmFile + ".br"
	}

	goroot, err := goEnv("GOROOT")
	if err != nil {
		return err
	}
	loaderBytes, err := wasm.Loader(goroot)
	if err != nil {
		return fmt.Errorf("read wasm_exec.js: %w", err)
	}
	// Both UI entry points and the standalone backend worker load this file.
	mediaReader, err := pageAssets.ReadFile("page/media-reader.js")
	if err != nil {
		return err
	}
	loaderBytes = append(append(loaderBytes, '\n', ';'), mediaReader...)
	loaderFile := hashedName("wasm_exec", ".js", loaderBytes)

	bootSrc := "page/boot.js"
	indexSrc := "page/index.html"
	if standaloneApp {
		bootSrc = "page/app-boot.js"
		indexSrc = "page/app.html"
	}
	bootJSBytes, err := pageAssets.ReadFile(bootSrc)
	if err != nil {
		return err
	}
	streamJS, err := pageAssets.ReadFile("page/load-wasm.js")
	if err != nil {
		return err
	}
	bootJSBytes = append(streamJS, bootJSBytes...)
	bootJSFile := hashedName("boot", ".js", bootJSBytes)

	var browserFSBytes []byte
	var browserFSFile string
	var backendRawWASM []byte
	var backendWASMFile string
	var backendWASMGzipFile string
	var backendWASMGzipBytes []byte
	var backendWASMBrotliFile string
	var backendWASMBrotliBytes []byte
	var backendWASMSumHex string
	var backendWorkerBytes []byte
	var backendWorkerFile string
	if standaloneApp {
		browserFSBytes, err = pageAssets.ReadFile("page/browser-fs.js")
		if err != nil {
			return err
		}
		browserFSFile = hashedName("browser-fs", ".js", browserFSBytes)

		backendWASMPath := filepath.Join(tmpDir, "backend.wasm")
		backendLDFlags := "-s " + ldflags
		bcmd := exec.Command("go", "build",
			"-trimpath", "-ldflags", backendLDFlags,
			"-o", backendWASMPath, "./apps/desktop/web/backend",
		)
		bcmd.Dir = root
		bcmd.Stdout = os.Stdout
		bcmd.Stderr = os.Stderr
		bcmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm", "CGO_ENABLED=0")
		if err := bcmd.Run(); err != nil {
			return fmt.Errorf("compile apps/desktop/web/backend for js/wasm: %w", err)
		}
		backendRawWASM, err = os.ReadFile(backendWASMPath)
		if err != nil {
			return err
		}
		bSum := sha256.Sum256(backendRawWASM)
		backendWASMSumHex = hex.EncodeToString(bSum[:])
		backendWASMFile = "amdl-backend." + backendWASMSumHex[:12] + ".wasm"
		backendWASMGzipFile = backendWASMFile + ".gz"

		backendWASMGzipBytes, backendWASMBrotliBytes, err = compressWASM(backendRawWASM, withBrotli, "backend wasm")
		if err != nil {
			return err
		}
		if withBrotli {
			backendWASMBrotliFile = backendWASMFile + ".br"
		}

		workerTmpl, err := pageAssets.ReadFile("page/backend-worker.js")
		if err != nil {
			return err
		}
		workerRepl := strings.NewReplacer(
			"{{BROWSER_FS_FILE}}", browserFSFile,
			"{{LOADER_FILE}}", loaderFile,
			"{{BACKEND_WASM_FILE}}", backendWASMFile,
			"{{BACKEND_WASM_RAW_BYTES}}", strconv.Itoa(len(backendRawWASM)),
			"{{WISP_URL}}", strings.TrimSpace(wispURL),
		)
		backendWorkerBytes = []byte(workerRepl.Replace(string(workerTmpl)))
		backendWorkerFile = hashedName("backend-worker", ".js", backendWorkerBytes)
	}

	bootCSSBytes, err := pageAssets.ReadFile("page/boot.css")
	if err != nil {
		return err
	}
	bootCSSFile := hashedName("boot", ".css", bootCSSBytes)

	artworkWorkerBytes, err := pageAssets.ReadFile("page/artwork-worker.js")
	if err != nil {
		return err
	}
	artworkWorkerFile := hashedName("artwork-worker", ".js", artworkWorkerBytes)

	workletJSBytes := []byte(audio.BrowserWorklet())
	workletJSFile := hashedName("pcm-worklet", ".js", workletJSBytes)

	iconBytes, err := os.ReadFile(filepath.Join(root, "apps", "desktop", "icon.png"))
	if err != nil {
		return fmt.Errorf("read apps/desktop/icon.png: %w", err)
	}
	iconFile := hashedName("icon", ".png", iconBytes)

	indexTmpl, err := pageAssets.ReadFile(indexSrc)
	if err != nil {
		return err
	}
	repl := strings.NewReplacer(
		"{{WASM_FILE}}", wasmFile,
		"{{WASM_RAW_BYTES}}", strconv.Itoa(len(rawWASM)),
		"{{BACKEND_WORKER_FILE}}", backendWorkerFile,
		"{{BACKEND_WASM_FILE}}", backendWASMFile,
		"{{BACKEND_WASM_RAW_BYTES}}", strconv.Itoa(len(backendRawWASM)),
		"{{ICON_FILE}}", iconFile,
		"{{BOOT_CSS_FILE}}", bootCSSFile,
		"{{LOADER_FILE}}", loaderFile,
		"{{BOOT_JS_FILE}}", bootJSFile,
		"{{BROWSER_FS_FILE}}", browserFSFile,
		"{{ARTWORK_WORKER_FILE}}", artworkWorkerFile,
		"{{WORKLET_JS_FILE}}", workletJSFile,
		"{{WISP_URL}}", strings.TrimSpace(wispURL),
	)
	indexBytes := []byte(repl.Replace(string(indexTmpl)))

	manifest := wasmconsole.Manifest{
		SchemaVersion:        wasmconsole.SchemaVersion,
		Version:              version,
		Commit:               commit,
		BuildDate:            buildDate,
		WASMFile:             wasmFile,
		WASMGzipFile:         wasmGzipFile,
		WASMBrotli:           brFile,
		WASMSha256:           wasmSumHex,
		WASMRawBytes:         int64(len(rawWASM)),
		WASMGzipBytes:        int64(len(gzBytes)),
		LoaderFile:           loaderFile,
		BootJSFile:           bootJSFile,
		BootCSSFile:          bootCSSFile,
		BrowserFSFile:        browserFSFile,
		BackendWorkerFile:    backendWorkerFile,
		BackendWASMFile:      backendWASMFile,
		BackendWASMGzipFile:  backendWASMGzipFile,
		BackendWASMBrotli:    backendWASMBrotliFile,
		BackendWASMSha256:    backendWASMSumHex,
		BackendWASMRawBytes:  int64(len(backendRawWASM)),
		BackendWASMGzipBytes: int64(len(backendWASMGzipBytes)),
		ArtworkWorkerFile:    artworkWorkerFile,
		WorkletJSFile:        workletJSFile,
		IconFile:             iconFile,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	manifestBytes = append(manifestBytes, '\n')

	files := map[string][]byte{
		"index.html":             indexBytes,
		wasmconsole.ManifestName: manifestBytes,
		wasmGzipFile:             gzBytes,
		loaderFile:               loaderBytes,
		bootJSFile:               bootJSBytes,
		bootCSSFile:              bootCSSBytes,
		artworkWorkerFile:        artworkWorkerBytes,
		workletJSFile:            workletJSBytes,
		iconFile:                 iconBytes,
	}
	if standaloneApp {
		// Standalone static hosts (e.g. website / Pages / python http.server)
		// serve the raw .wasm directly with on-the-fly CDN compression.
		files[wasmFile] = rawWASM
		files[browserFSFile] = browserFSBytes
		files[backendWorkerFile] = backendWorkerBytes
		files[backendWASMFile] = backendRawWASM
		files[backendWASMGzipFile] = backendWASMGzipBytes
		if backendWASMBrotliFile != "" {
			files[backendWASMBrotliFile] = backendWASMBrotliBytes
		}
	}
	if brFile != "" {
		files[brFile] = brBytes
	}

	if err := publishBundleDir(outDir, files); err != nil {
		return err
	}
	if _, err := wasmconsole.LoadManifest(outDir); err != nil {
		return fmt.Errorf("verify built manifest: %w", err)
	}

	if archivePath != "" {
		archiveFiles := files
		if standaloneApp && brFile != "" {
			// Release archives for Cloudflare edge / self-hosted templates serve
			// pre-compressed .wasm.br directly; omit redundant raw/.gz duplicates
			// to keep the release tarball lean (~22 MB instead of ~80 MB).
			archiveFiles = make(map[string][]byte, len(files))
			for k, v := range files {
				if k == wasmFile || k == wasmGzipFile || k == backendWASMFile || k == backendWASMGzipFile {
					continue
				}
				archiveFiles[k] = v
			}
		}
		if err := writeTarGz(archivePath, archiveFiles); err != nil {
			return err
		}
	}

	fmt.Printf("wrote %s (%s raw %.2f MB, gzip %.2f MB)\n",
		outDir, wasmFile, float64(len(rawWASM))/1e6, float64(len(gzBytes))/1e6)
	return nil
}

func hashedName(prefix, ext string, body []byte) string {
	sum := sha256.Sum256(body)
	return prefix + "." + hex.EncodeToString(sum[:6]) + ext
}

// verifyOwnedOutputDir refuses to overwrite or delete outDir when it already
// exists with files that do not belong to a previously built WASM console
// bundle, or when outDir points to the filesystem root or current working
// directory.
func verifyOwnedOutputDir(outDir string) error {
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return fmt.Errorf("resolve output dir: %w", err)
	}
	if absOut == filepath.Dir(absOut) {
		return fmt.Errorf("refusing to write bundle to filesystem root %q", outDir)
	}
	if wd, err := os.Getwd(); err == nil {
		if absWD, err := filepath.Abs(wd); err == nil && absOut == absWD {
			return fmt.Errorf("refusing to overwrite working directory %q with bundle output", outDir)
		}
	}
	info, err := os.Lstat(absOut)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect output dir %q: %w", outDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("output path %q exists and is not a directory", outDir)
	}
	entries, err := os.ReadDir(absOut)
	if err != nil {
		return fmt.Errorf("read output dir %q: %w", outDir, err)
	}
	if len(entries) == 0 {
		return nil
	}
	manifest, err := wasmconsole.LoadManifest(absOut)
	if err != nil {
		return fmt.Errorf("refusing to overwrite non-empty directory %q without a valid %s", outDir, wasmconsole.ManifestName)
	}
	known := map[string]bool{
		"index.html":             true,
		wasmconsole.ManifestName: true,
		manifest.WASMFile:        true,
		manifest.WASMGzipFile:    true,
		manifest.LoaderFile:      true,
		manifest.BootJSFile:      true,
		manifest.BootCSSFile:     true,
	}
	if manifest.WASMBrotli != "" {
		known[manifest.WASMBrotli] = true
	}
	if manifest.BrowserFSFile != "" {
		known[manifest.BrowserFSFile] = true
	}
	if manifest.BackendWorkerFile != "" {
		known[manifest.BackendWorkerFile] = true
	}
	if manifest.BackendWASMFile != "" {
		known[manifest.BackendWASMFile] = true
	}
	if manifest.BackendWASMGzipFile != "" {
		known[manifest.BackendWASMGzipFile] = true
	}
	if manifest.BackendWASMBrotli != "" {
		known[manifest.BackendWASMBrotli] = true
	}
	if manifest.ArtworkWorkerFile != "" {
		known[manifest.ArtworkWorkerFile] = true
	}
	if manifest.WorkletJSFile != "" {
		known[manifest.WorkletJSFile] = true
	}
	if manifest.IconFile != "" {
		known[manifest.IconFile] = true
	}
	for _, e := range entries {
		if e.IsDir() || !known[e.Name()] {
			return fmt.Errorf("refusing to overwrite directory %q containing unrelated entry %q", outDir, e.Name())
		}
	}
	return nil
}

func publishBundleDir(outDir string, files map[string][]byte) error {
	if err := verifyOwnedOutputDir(outDir); err != nil {
		return err
	}
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return err
	}
	parent := filepath.Dir(absOut)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	stageDir, err := os.MkdirTemp(parent, ".wasm-build-stage-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(stageDir, name), body, 0o644); err != nil {
			return err
		}
	}
	if _, err := wasmconsole.LoadManifest(stageDir); err != nil {
		return fmt.Errorf("verify staged manifest: %w", err)
	}
	backupDir := filepath.Join(parent, ".wasm-build-prev-"+filepath.Base(stageDir))
	hadPrev := false
	if _, err := os.Lstat(absOut); err == nil {
		if err := os.Rename(absOut, backupDir); err != nil {
			return fmt.Errorf("move previous bundle dir aside: %w", err)
		}
		hadPrev = true
	}
	if err := os.Rename(stageDir, absOut); err != nil {
		if hadPrev {
			_ = os.Rename(backupDir, absOut)
		}
		return fmt.Errorf("publish bundle dir: %w", err)
	}
	if hadPrev {
		_ = os.RemoveAll(backupDir)
	}
	return nil
}

func writeTarGz(archivePath string, files map[string][]byte) error {
	if err := os.MkdirAll(filepath.Dir(archivePath), 0o755); err != nil {
		return err
	}
	f, err := os.Create(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	// The large .wasm payload is already gzip-9 compressed inside the archive,
	// so BestSpeed avoids wasting CPU trying to re-compress it while still
	// shrinking index.html, wasm_exec.js, and manifest.json.
	zw, err := gzip.NewWriterLevel(f, gzip.BestSpeed)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(zw)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		body := files[name]
		if err := tw.WriteHeader(&tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(body)),
		}); err != nil {
			_ = tw.Close()
			_ = zw.Close()
			return err
		}
		if _, err := tw.Write(body); err != nil {
			_ = tw.Close()
			_ = zw.Close()
			return err
		}
	}
	if err := tw.Close(); err != nil {
		_ = zw.Close()
		return err
	}
	return zw.Close()
}

// compressWASM produces the gzip-9 stream and, when withBrotli is set, the
// brotli-9 sibling stream concurrently over the same read-only WASM buffer.
func compressWASM(raw []byte, withBrotli bool, label string) ([]byte, []byte, error) {
	var brBin string
	if withBrotli {
		var err error
		brBin, err = exec.LookPath("brotli")
		if err != nil {
			return nil, nil, fmt.Errorf("brotli CLI not found on PATH (required for -brotli): %w", err)
		}
	}

	compressGzip := func() ([]byte, error) {
		var gzBuf bytes.Buffer
		zw, err := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression)
		if err != nil {
			return nil, err
		}
		if _, err := zw.Write(raw); err != nil {
			_ = zw.Close()
			return nil, err
		}
		if err := zw.Close(); err != nil {
			return nil, err
		}
		return gzBuf.Bytes(), nil
	}

	if !withBrotli {
		gzBytes, err := compressGzip()
		return gzBytes, nil, err
	}

	var (
		gzBytes []byte
		gzErr   error
		brBytes []byte
		brErr   error
		wg      sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		gzBytes, gzErr = compressGzip()
	}()
	go func() {
		defer wg.Done()
		brCmd := exec.Command(brBin, "-q", "9", "-c")
		brCmd.Stdin = bytes.NewReader(raw)
		out, err := brCmd.Output()
		if err != nil {
			brErr = fmt.Errorf("brotli compress %s: %w", label, err)
			return
		}
		brBytes = out
	}()
	wg.Wait()
	if gzErr != nil {
		return nil, nil, gzErr
	}
	if brErr != nil {
		return nil, nil, brErr
	}
	return gzBytes, brBytes, nil
}

func goEnv(key string) (string, error) {
	out, err := exec.Command("go", "env", key).Output()
	if err != nil {
		return "", fmt.Errorf("go env %s: %w", key, err)
	}
	v := strings.TrimSpace(string(out))
	if v == "" || v == os.DevNull {
		return "", fmt.Errorf("go env %s is empty", key)
	}
	return v, nil
}
