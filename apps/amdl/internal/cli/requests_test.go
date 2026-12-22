package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const accountsBody = `{"accounts":[
 {"id":"a1","name":"a@icloud.com","region":"us","position":0,"default":true,"library_sync":true,"apple_library":true,"state":"active","added_at":"2026-11-02T08:30:00Z"},
 {"id":"b2","name":"b@icloud.com","region":"jp","position":1,"default":false,"library_sync":false,"apple_library":false,"state":"active","added_at":"2026-11-02T08:30:00Z"},
 {"id":"c3","name":"c@icloud.com","region":"kr","position":2,"default":false,"library_sync":false,"apple_library":false,"state":"active","added_at":"2026-11-02T08:30:00Z"},
 {"id":"d4","name":"d@icloud.com","region":"kr","position":3,"default":false,"library_sync":false,"apple_library":false,"state":"active","added_at":"2026-11-02T08:30:00Z"}]}`

// recordingServer answers GET /accounts with accountsBody, which commands
// read to turn a region or an Apple ID into an account id, and every other
// request with answer (default {}), and records those other requests as
// "METHOD /path?query body", the query sorted.
func recordingServer(t *testing.T, answer string) (*httptest.Server, func() []string) {
	t.Helper()
	if answer == "" {
		answer = `{}`
	}
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/accounts" {
			_, _ = w.Write([]byte(accountsBody))
			return
		}
		line := r.Method + " " + r.URL.Path
		if q := r.URL.Query().Encode(); q != "" {
			line += "?" + q
		}
		mu.Lock()
		seen = append(seen, strings.TrimSpace(line+" "+string(body)))
		mu.Unlock()
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// Each command's arguments and flags become one HTTP request (or a few),
// and a refused command sends none. The MCP tools build theirs from the
// same capability table (internal/mcpserver's route tests).
func TestCommandsSendTheirRequests(t *testing.T) {
	const pending = `{"accepted":1,"rejected":0,"results":[{"url":"https://music.apple.com/us/artist/x/1","status":"pending"}]}`
	for _, c := range []struct {
		args    []string
		answer  string
		want    []string
		code    int
		errCode string
		stderr  string
	}{
		{args: []string{"search", "igor tyler", "--types", "albums", "--limit", "3"},
			want: []string{"GET /api/v1/search?limit=3&term=igor+tyler&types=albums"}},
		// --storefront reaches the catalog routes; without it the default
		// stays the backend's.
		{args: []string{"search", "yorushika", "--storefront", "jp"},
			want: []string{"GET /api/v1/search?storefront=jp&term=yorushika"}},
		{args: []string{"search", "yorushika"},
			want: []string{"GET /api/v1/search?term=yorushika"}},
		{args: []string{"artists", "albums", "7", "--storefront", "jp"},
			want: []string{"GET /api/v1/artists/7/albums?storefront=jp"}},
		{args: []string{"albums", "get", "1783644603", "--storefront", "cn"},
			want: []string{"GET /api/v1/albums/1783644603?storefront=cn"}},
		{args: []string{"rules", "set", "credits", "--conditions", `[{"field":"artist","op":"contains","value":"A, B"}]`, "--actions", `[{"processor":"join","params":{"separator":"; "}}]`},
			want: []string{`PUT /api/v1/rules/credits {"actions":[{"params":{"separator":"; "},"processor":"join"}],"conditions":[{"field":"artist","op":"contains","value":"A, B"}]}`}},
		{args: []string{"rules", "set", "credits", "--conditions", "[]", "--tests", "[]"},
			want: []string{`PUT /api/v1/rules/credits {"conditions":[],"tests":[]}`}},
		{args: []string{"rules", "set", "credits", "--actions", `["bad"]`}},
		{args: []string{"jobs", "list", "--status", "failed"},
			want: []string{"GET /api/v1/downloads?status=failed"}},
		{args: []string{"jobs", "retry", "job_x"},
			want: []string{"POST /api/v1/downloads/job_x/retry"}},
		{args: []string{"jobs", "delete", "job_x", "--yes"},
			want: []string{"DELETE /api/v1/downloads/job_x?record=true"}},
		{args: []string{"download", "https://music.apple.com/us/artist/x/1", "--watch", "--progress-interval", "20s"}, answer: pending,
			want: []string{`POST /api/v1/downloads {"urls":["https://music.apple.com/us/artist/x/1"]}`}},
		// An artist link's releases reach the body as include.
		{args: []string{"download", "https://music.apple.com/us/artist/x/1", "--include", "singles"}, answer: pending,
			want: []string{`POST /api/v1/downloads {"include":"singles","urls":["https://music.apple.com/us/artist/x/1"]}`}},
		{args: []string{"download", "https://music.apple.com/us/artist/x/1", "--include", "music_videos"}, answer: pending,
			want: []string{`POST /api/v1/downloads {"include":"music_videos","urls":["https://music.apple.com/us/artist/x/1"]}`}},
		// Refused before anything is sent.
		{args: []string{"download", "https://music.apple.com/us/artist/x/1", "--include", "eps"}},
		// --tracks parses 1-based indices and ranges, sorted and deduplicated.
		{args: []string{"download", "https://music.apple.com/us/album/x/1", "--tracks", "5-7,1,3,5"}, answer: pending,
			want: []string{`POST /api/v1/downloads {"tracks":[1,3,5,6,7],"urls":["https://music.apple.com/us/album/x/1"]}`}},
		// Invalid --tracks syntax is refused before anything is sent.
		{args: []string{"download", "https://music.apple.com/us/album/x/1", "--tracks", "5-3"}, code: exitInput},
		{args: []string{"download", "https://music.apple.com/us/album/x/1", "--tracks", "0"}, code: exitInput},
		{args: []string{"download", "https://music.apple.com/us/album/x/1", "--tracks", "-1"}, code: exitInput},
		{args: []string{"download", "https://music.apple.com/us/album/x/1", "--tracks", "1,,2"}, code: exitInput},
		{args: []string{"download", "https://music.apple.com/us/album/x/1", "--tracks", "abc"}, code: exitInput},
		{args: []string{"library", "check", "--kind", "albums", "--id", "1"},
			want: []string{`POST /api/v1/library/check {"id":"1","kind":"albums"}`}},
		// An account named by region, Apple ID or id reaches the route as
		// its id.
		{args: []string{"accounts", "set", "JP", "--library-sync", "on", "--apple-library", "off"},
			want: []string{`PATCH /api/v1/accounts/b2 {"apple_library":false,"library_sync":true}`}},
		{args: []string{"accounts", "set", "b@icloud.com", "--default"},
			want: []string{`PATCH /api/v1/accounts/b2 {"position":0}`}},
		{args: []string{"accounts", "delete", "jp", "--yes"},
			want: []string{"DELETE /api/v1/accounts/b2"}},
		{args: []string{"accounts", "subscription", "jp"},
			want: []string{"GET /api/v1/accounts/b2/subscription"}},
		{args: []string{"accounts", "devices", "list", "jp"},
			want: []string{"GET /api/v1/accounts/b2/devices"}},
		{args: []string{"accounts", "devices", "remove", "jp", "dev-guid-1", "--yes"},
			want: []string{"DELETE /api/v1/accounts/b2/devices/dev-guid-1"}},
		{args: []string{"system", "storage-probe"},
			want: []string{"POST /api/v1/system/storage-probe {}"}},
		{args: []string{"system", "storage-probe", "--refresh"},
			want: []string{`POST /api/v1/system/storage-probe {"refresh":true}`}},
		{args: []string{"system", "test-network", "media_cdn_ip", "--value", "17.253.144.10"},
			want: []string{`POST /api/v1/config/test-network {"target":"media_cdn_ip","value":"17.253.144.10"}`}},
		{args: []string{"system", "test-network", "catalog_proxy", "--value", ""},
			want: []string{`POST /api/v1/config/test-network {"target":"catalog_proxy","value":""}`}},
		{args: []string{"apple-library", "list", "albums", "--account", "jp"},
			want: []string{"GET /api/v1/apple-library/albums?account=b2"}},
		{args: []string{"apple-library", "tracks", "p.1", "--account", "b2"},
			want: []string{"GET /api/v1/apple-library/playlists/p.1/tracks?account=b2"}},
		{args: []string{"apple-library", "sync", "--account", "us", "--mode", "incremental"},
			want: []string{`POST /api/v1/apple-library/sync {"account":"a1","mode":"incremental"}`}},
		{args: []string{"apple-library", "download", "albums", "--account", "jp", "--preview"},
			want: []string{`POST /api/v1/apple-library/download {"account":"b2","kind":"albums","preview":true}`}},
		{args: []string{"library", "sync", "reset", "--account", "jp", "--yes"},
			want: []string{`POST /api/v1/library-sync/reset {"account":"b2"}`}},
		{args: []string{"library", "sync", "reset", "--yes"},
			want: []string{`POST /api/v1/library-sync/reset {}`}},
		{args: []string{"wrapper", "logout", "--account-id", "jp", "--yes"},
			want: []string{`POST /api/v1/wrapper/logout {"account_id":"b2"}`}},
		// Refused before anything is sent.
		{args: []string{"accounts", "set", "jp"}},
		{args: []string{"accounts", "set", "jp", "--library-sync", "maybe"}},
		{args: []string{"accounts", "set"}},
		{args: []string{"accounts", "set", "jp", "--default", "--position", "2"}},
		{args: []string{"accounts", "delete", "kr", "--yes"}, code: exitInput, stderr: "c3 (kr), d4 (kr)"},
		{args: []string{"accounts", "delete", "fr", "--yes"}, code: exitNotFound, errCode: "account_not_found"},
		{args: []string{"accounts", "delete", "jp"}},
		{args: []string{"accounts", "devices", "remove", "jp", "dev-guid-1"}, code: exitConfirm, stderr: "90-day"},
		{args: []string{"system", "test-network", "bad_target"}, code: exitInput},
		{args: []string{"system", "test-network", "catalog_proxy", "--token-stdin"}, code: exitInput},
		{args: []string{"jobs", "delete", "job_x"}},
		{args: []string{"jobs", "delete", "job_x", "--dry-run"}},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			srv, seen := recordingServer(t, c.answer)
			r := run(t, srv, "", c.args...)
			if refused := len(c.want) == 0 && !strings.Contains(strings.Join(c.args, " "), "--dry-run"); refused == (r.code == 0) {
				t.Errorf("exit %d, stderr %s", r.code, r.stderr)
			}
			if c.code != 0 && r.code != c.code {
				t.Errorf("exit %d, want %d (stderr %s)", r.code, c.code, r.stderr)
			}
			if c.errCode != "" && errorCode(t, r.stderr) != c.errCode {
				t.Errorf("errorCode = %q, want %q", errorCode(t, r.stderr), c.errCode)
			}
			if c.stderr != "" && !strings.Contains(r.stderr, c.stderr) {
				t.Errorf("stderr %q lacks %q", r.stderr, c.stderr)
			}
			if got := seen(); strings.Join(got, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("requests\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

func TestSystemTestNetworkSavedConfigAndTokenStdin(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/config" {
			_, _ = w.Write([]byte(`{"config":{"catalog":{"proxy":"http://user:***@proxy.local:8080"},"download":{"media_cdn_ip":"17.253.144.10"},"wrapper":{"address":"http://w.local:10020","token":"..."}}}`))
			return
		}
		mu.Lock()
		seen = append(seen, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(body)))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"succeeded":true,"latency_ms":12}`))
	}))
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		name  string
		stdin string
		args  []string
		want  string
	}{
		{
			name: "saved catalog_proxy",
			args: []string{"system", "test-network", "catalog_proxy"},
			want: `POST /api/v1/config/test-network {"target":"catalog_proxy","value":"http://user:***@proxy.local:8080"}`,
		},
		{
			name: "saved remote_wrapper reuses masked token",
			args: []string{"system", "test-network", "remote_wrapper"},
			want: `POST /api/v1/config/test-network {"target":"remote_wrapper","token":"...","value":"http://w.local:10020"}`,
		},
		{
			name:  "remote_wrapper with --value and --token-stdin",
			stdin: "secret-token\n",
			args:  []string{"system", "test-network", "remote_wrapper", "--value", "http://new.local:10020", "--token-stdin"},
			want:  `POST /api/v1/config/test-network {"target":"remote_wrapper","token":"secret-token","value":"http://new.local:10020"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			seen = nil
			mu.Unlock()
			r := run(t, srv, tc.stdin, tc.args...)
			if r.code != exitOK {
				t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
			}
			mu.Lock()
			got := strings.Join(seen, "\n")
			mu.Unlock()
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDownloadBatchFileAndStdinComments(t *testing.T) {
	const accepted = `{"accepted":2,"rejected":0,"results":[{"url":"https://music.apple.com/us/album/a/1","status":"pending"},{"url":"https://music.apple.com/us/album/b/2","status":"pending"}]}`
	dir := t.TempDir()
	batchPath := filepath.Join(dir, "urls.txt")
	content := "\uFEFF# Favorites\n" +
		"  https://music.apple.com/us/album/a/1  # inline comment\n" +
		"\n" +
		"   # indented comment\n" +
		"https://music.apple.com/us/album/b/2\thttps://music.apple.com/us/album/c/3 # two on one line\n"
	if err := os.WriteFile(batchPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	commentOnlyPath := filepath.Join(dir, "empty.txt")
	if err := os.WriteFile(commentOnlyPath, []byte("# only comments\n\n   # and blanks\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name  string
		stdin string
		args  []string
		want  []string
		code  int
	}{
		{
			name: "long --file flag with comments and --tracks",
			args: []string{"download", "--file", batchPath, "--tracks", "1,3-4"},
			want: []string{`POST /api/v1/downloads {"tracks":[1,3,4],"urls":["https://music.apple.com/us/album/a/1","https://music.apple.com/us/album/b/2","https://music.apple.com/us/album/c/3"]}`},
		},
		{
			name: "short -f flag",
			args: []string{"download", "-f", batchPath},
			want: []string{`POST /api/v1/downloads {"urls":["https://music.apple.com/us/album/a/1","https://music.apple.com/us/album/b/2","https://music.apple.com/us/album/c/3"]}`},
		},
		{
			name:  "stdin positional dash strips comments",
			stdin: "# header\nhttps://music.apple.com/us/album/a/1 # note\n\nhttps://music.apple.com/us/album/b/2\n",
			args:  []string{"download", "-"},
			want:  []string{`POST /api/v1/downloads {"urls":["https://music.apple.com/us/album/a/1","https://music.apple.com/us/album/b/2"]}`},
		},
		{
			name:  "-f dash reads stdin with comment stripping",
			stdin: "# comment\nhttps://music.apple.com/us/album/a/1\n",
			args:  []string{"download", "-f", "-"},
			want:  []string{`POST /api/v1/downloads {"urls":["https://music.apple.com/us/album/a/1"]}`},
		},
		{
			name: "comment-only file rejected",
			args: []string{"download", "-f", commentOnlyPath},
			code: exitInput,
		},
		{
			name:  "comment-only stdin rejected",
			stdin: "# nothing here\n   \n",
			args:  []string{"download", "-"},
			code:  exitInput,
		},
		{
			name: "missing file rejected",
			args: []string{"download", "-f", filepath.Join(dir, "missing.txt")},
			code: exitInput,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := recordingServer(t, accepted)
			r := run(t, srv, tc.stdin, tc.args...)
			if tc.code != 0 {
				if r.code != tc.code {
					t.Fatalf("exit %d, want %d (stderr %s)", r.code, tc.code, r.stderr)
				}
			} else if r.code != exitOK {
				t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
			}
			if got := seen(); strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Errorf("requests\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}
