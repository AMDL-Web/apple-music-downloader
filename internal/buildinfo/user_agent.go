package buildinfo

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
)

const amcoreModulePath = "github.com/SyngUp/amcore-hiro-go"

var (
	appMu   sync.RWMutex
	appName string

	platformOnce sync.Once
	platformInfo []string
)

// SetApp records the active AMDL runtime surface (for example "desktop",
// "server", or "browser-standalone") included in outgoing User-Agent headers.
func SetApp(name string) {
	cleaned := sanitizeCommentToken(name)
	appMu.Lock()
	appName = cleaned
	appMu.Unlock()
}

// App returns the active AMDL runtime surface set via [SetApp], or "".
func App() string {
	appMu.RLock()
	name := appName
	appMu.RUnlock()
	return name
}

// UserAgent returns the RFC 9110 User-Agent header declaring AMDL's version,
// build metadata, host platform, OS version/environment, runtime surface, and
// Go toolchain, with optional trailing product tokens (for example
// "amdl-alac-repair/v2" or "mygo-updater").
func UserAgent(extraProducts ...string) string {
	return formatWrapperUserAgent(wrapperUAInput{
		Build:           Get(),
		App:             App(),
		GOOS:            runtime.GOOS,
		GOARCH:          runtime.GOARCH,
		PlatformDetails: cachedPlatformDetails(),
		GoVersion:       runtime.Version(),
		ExtraProducts:   extraProducts,
	})
}

// WrapperUserAgent returns the RFC 9110 User-Agent header sent to remote
// wrapper backends, including the amcore-hiro-go module version when known.
func WrapperUserAgent() string {
	bi, _ := debug.ReadBuildInfo()
	return formatWrapperUserAgent(wrapperUAInput{
		Build:           Get(),
		App:             App(),
		GOOS:            runtime.GOOS,
		GOARCH:          runtime.GOARCH,
		PlatformDetails: cachedPlatformDetails(),
		GoVersion:       runtime.Version(),
		SDKVersion:      depVersion(bi, amcoreModulePath),
	})
}

type wrapperUAInput struct {
	Build           Info
	App             string
	GOOS            string
	GOARCH          string
	PlatformDetails []string
	GoVersion       string
	SDKVersion      string
	ExtraProducts   []string
}

func formatWrapperUserAgent(in wrapperUAInput) string {
	ver := normalizeProductVersion(in.Build.Version)
	comments := make([]string, 0, 8)
	if plat := formatPlatformPair(in.GOOS, in.GOARCH); plat != "" {
		comments = append(comments, plat)
	}
	for _, detail := range in.PlatformDetails {
		if d := sanitizeCommentToken(detail); d != "" {
			comments = append(comments, d)
		}
	}
	if app := sanitizeCommentToken(in.App); app != "" {
		comments = append(comments, app)
	}
	if gv := sanitizeCommentToken(in.GoVersion); gv != "" {
		comments = append(comments, gv)
	}
	if commit := sanitizeCommentToken(in.Build.Commit); commit != "" {
		comments = append(comments, "commit "+commit)
	}
	if built := sanitizeCommentToken(in.Build.BuildDate); built != "" {
		comments = append(comments, "built "+built)
	}

	var b strings.Builder
	b.WriteString("AMDL/")
	b.WriteString(ver)
	if len(comments) > 0 {
		b.WriteString(" (")
		b.WriteString(strings.Join(comments, "; "))
		b.WriteByte(')')
	}
	if sdk := normalizeProductVersionOrEmpty(in.SDKVersion); sdk != "" {
		b.WriteString(" amcore-hiro-go/")
		b.WriteString(sdk)
	}
	for _, raw := range in.ExtraProducts {
		if prod := sanitizeExtraProduct(raw); prod != "" {
			b.WriteByte(' ')
			b.WriteString(prod)
		}
	}
	return b.String()
}

func cachedPlatformDetails() []string {
	platformOnce.Do(func() {
		platformInfo = detectPlatformDetails()
	})
	return platformInfo
}

func depVersion(bi *debug.BuildInfo, path string) string {
	if bi == nil {
		return ""
	}
	for _, dep := range bi.Deps {
		if dep == nil || dep.Path != path {
			continue
		}
		if dep.Replace != nil {
			if v := cleanDepVersion(dep.Replace.Version); v != "" {
				return v
			}
		}
		if v := cleanDepVersion(dep.Version); v != "" {
			return v
		}
	}
	return ""
}

func cleanDepVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || v == "(devel)" {
		return ""
	}
	return v
}

func normalizeProductVersion(v string) string {
	if norm := normalizeProductVersionOrEmpty(v); norm != "" {
		return norm
	}
	return "dev"
}

func normalizeProductVersionOrEmpty(v string) string {
	v = sanitizeProductToken(v)
	if len(v) >= 2 && (v[0] == 'v' || v[0] == 'V') && v[1] >= '0' && v[1] <= '9' {
		return v[1:]
	}
	return v
}

func formatPlatformPair(goos, goarch string) string {
	goos = sanitizeCommentToken(goos)
	goarch = sanitizeCommentToken(goarch)
	switch {
	case goos != "" && goarch != "":
		return fmt.Sprintf("%s/%s", goos, goarch)
	case goos != "":
		return goos
	case goarch != "":
		return goarch
	default:
		return ""
	}
}

// sanitizeExtraProduct keeps RFC 9110 product[/product-version] syntax (at most
// one "/" separating non-empty product name and version tokens).
func sanitizeExtraProduct(raw string) string {
	if idx := strings.IndexAny(raw, "\r\n"); idx >= 0 {
		raw = raw[:idx]
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	name, ver, hasSlash := strings.Cut(raw, "/")
	name = sanitizeProductToken(name)
	if name == "" {
		return ""
	}
	if !hasSlash {
		return name
	}
	ver = sanitizeProductToken(ver)
	if ver == "" {
		return name
	}
	return name + "/" + ver
}

// sanitizeProductToken keeps only RFC 9110 tchar-safe printable ASCII bytes
// (excluding spaces and delimiters like parentheses, semicolons, slashes).
func sanitizeProductToken(raw string) string {
	if idx := strings.IndexAny(raw, "\r\n"); idx >= 0 {
		raw = raw[:idx]
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < 0x21 || c > 0x7e {
			continue
		}
		switch c {
		case '(', ')', ';', '/', '\\', '"':
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// sanitizeCommentToken normalizes a single semicolon-delimited item inside the
// User-Agent parenthesized comment, removing CR/LF, control bytes, parentheses,
// and semicolons.
func sanitizeCommentToken(raw string) string {
	if idx := strings.IndexAny(raw, "\r\n"); idx >= 0 {
		raw = raw[:idx]
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	prevSpace := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == ' ' || c == '\t' {
			if b.Len() > 0 && !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		if c < 0x21 || c > 0x7e {
			continue
		}
		switch c {
		case '(', ')', ';', '\\':
			continue
		}
		b.WriteByte(c)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}
