package mvstream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/hls"
)

// ResourceURL copies the signed query string (such as Apple's CDN
// accessKey) from a variant/rendition playlist URL onto a same-origin init or
// media segment URL when RFC 3986 relative resolution left it without a query.
// Cross-origin URLs are never modified so auth tokens are never leaked.
func ResourceURL(playlistURL, resourceURL string) string {
	bu, err := url.Parse(playlistURL)
	if err != nil || bu.RawQuery == "" {
		return resourceURL
	}
	tu, err := url.Parse(resourceURL)
	if err != nil || tu.RawQuery != "" {
		return resourceURL
	}
	if strings.EqualFold(bu.Scheme, tu.Scheme) && strings.EqualFold(bu.Host, tu.Host) {
		tu.RawQuery = bu.RawQuery
		return tu.String()
	}
	return resourceURL
}

func Fetch(ctx context.Context, hc *http.Client, rawURL string, br *hls.ByteRange) ([]byte, error) {
	var buf bytes.Buffer
	if err := Stream(ctx, hc, rawURL, br, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func parseContentRange(raw string) (start, end int64, ok bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(raw), "bytes ") {
		return 0, 0, false
	}
	spec := strings.TrimSpace(raw[6:])
	rangePart, _, hasSlash := strings.Cut(spec, "/")
	if !hasSlash {
		return 0, 0, false
	}
	startStr, endStr, hasDash := strings.Cut(strings.TrimSpace(rangePart), "-")
	if !hasDash {
		return 0, 0, false
	}
	s, err1 := strconv.ParseInt(strings.TrimSpace(startStr), 10, 64)
	e, err2 := strconv.ParseInt(strings.TrimSpace(endStr), 10, 64)
	if err1 != nil || err2 != nil || s < 0 || e < s {
		return 0, 0, false
	}
	return s, e, true
}

func Stream(ctx context.Context, hc *http.Client, rawURL string, br *hls.ByteRange, dst io.Writer) error {
	return stream(ctx, hc, rawURL, br, dst, 0)
}

func stream(ctx context.Context, hc *http.Client, rawURL string, br *hls.ByteRange, dst io.Writer, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	isRange := br != nil && br.Length > 0
	if isRange {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", br.Offset, br.Offset+br.Length-1))
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body := io.Reader(resp.Body)
	if limit > 0 {
		if resp.ContentLength > limit {
			return fmt.Errorf("mv: response exceeds %d bytes", limit)
		}
		body = io.LimitReader(body, limit+1)
	}

	if isRange {
		if resp.StatusCode != http.StatusPartialContent {
			return fmt.Errorf("HTTP %d for Range request %s (want 206 Partial Content)", resp.StatusCode, rawURL)
		}
		wantEnd := br.Offset + br.Length - 1
		gotStart, gotEnd, ok := parseContentRange(resp.Header.Get("Content-Range"))
		// Cross-origin Fetch can hide Content-Range even for valid 206s.
		// Still require the exact payload length; never accept a 200.
		hidden := runtime.GOOS == "js" && resp.Header.Get("Content-Range") == ""
		if !hidden && (!ok || gotStart != br.Offset || gotEnd != wantEnd) {
			return fmt.Errorf("unexpected Content-Range %q fetching %s (want bytes %d-%d/*)", resp.Header.Get("Content-Range"), rawURL, br.Offset, wantEnd)
		}
		if resp.ContentLength >= 0 && resp.ContentLength != br.Length {
			return fmt.Errorf("Content-Length mismatch fetching %s: got %d, want %d", rawURL, resp.ContentLength, br.Length)
		}
		n, err := io.Copy(dst, body)
		if err != nil {
			return err
		}
		if n != br.Length {
			return fmt.Errorf("incomplete Range read fetching %s: got %d of %d bytes", rawURL, n, br.Length)
		}
		return nil
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, rawURL)
	}
	n, err := io.Copy(dst, body)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("empty response (0 bytes) fetching %s", rawURL)
	}
	if limit > 0 && n > limit {
		return fmt.Errorf("mv: response exceeds %d bytes", limit)
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return fmt.Errorf("incomplete read fetching %s: got %d of %d bytes", rawURL, n, resp.ContentLength)
	}
	return nil
}
