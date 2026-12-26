package setup

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/region"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/format"
)

// Line is one finding of a test: its state and what it found.
type Line struct {
	State State
	Text  string
}

// Server is what a test found about a remote amdl, each part Unchecked when
// an earlier one failed. State is Ready when the server answered as an amdl,
// else Failed. Anything not Ready there is fixed on that server.
type Server struct {
	Address string
	State   State
	// ReachLocal is true when Reach failed locally (invalid URL or unreachable
	// address from this machine) rather than a fault reported on the server.
	ReachLocal bool
	// Reach is the server's answer and version; Account the Apple ID its
	// wrapper has signed in; Folder its downloads folder.
	Reach, Account, Folder Line
	Taken                  time.Duration
}

// serverTimeout bounds a whole test of a server.
const serverTimeout = 15 * time.Second

// lowSpace is the free space below which a downloads folder is reported as
// nearly full: about one lossless album in high resolution.
const lowSpace = 2 << 30

// TestServer tests the amdl at address off the UI thread. Server keeps the
// last finished test until the answer replaces it, so a screen that shows it
// does not drop its rows for a test that answers within a frame.
func (s *Setup) TestServer(address string) {
	s.testGen++
	gen := s.testGen
	s.Testing = address
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), serverTimeout)
		defer cancel()
		got := s.deps.Diagnose(ctx, address)
		s.post(func() {
			if s.testGen == gen {
				s.Server, s.Testing = got, ""
			}
		})
	}()
}

// ForgetServer drops the last test and any test still running, whose answer
// then lands nowhere.
func (s *Setup) ForgetServer() {
	s.testGen++
	s.Server, s.Testing = Server{}, ""
}

// Diagnose tests the amdl at address for a client of version mine.
func Diagnose(ctx context.Context, address, mine string) Server {
	if !mode.ValidateServerURL(address) {
		return Server{
			Address:    address,
			State:      Failed,
			ReachLocal: true,
			Reach:      Line{Failed, locales.ConnInvalidAddress()},
		}
	}
	c, err := client.New(address)
	if err != nil {
		return Server{Address: address, State: Failed, ReachLocal: true, Reach: Line{Failed, locales.ConnInvalidAddress()}}
	}
	return DiagnoseClient(ctx, c, address, mine)
}

// DiagnoseClient is Diagnose through c, a client of the amdl at address.
func DiagnoseClient(ctx context.Context, c *client.Client, address, mine string) Server {
	sv := Server{Address: address, State: Failed}
	start := time.Now()
	h, err := c.Health(ctx)
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Code == "invalid_health_response" {
			sv.Reach = Line{Failed, locales.ConnNotAMDLServer()}
			return sv
		}
		sv.ReachLocal = !errors.As(err, &apiErr)
		sv.Reach = Line{Failed, locales.SetupServerNoAnswer(friendlyShort(err))}
		return sv
	}
	if h.Status != "ok" {
		sv.Reach = Line{Failed, locales.ConnServerUnhealthy()}
		return sv
	}
	sys, err := c.System(ctx)
	sv.Taken = time.Since(start)
	if err != nil {
		sv.Reach = Line{Failed, locales.SetupServerNotAMDL(friendlyShort(err))}
		return sv
	}
	if strings.TrimSpace(sys.Version) == "" {
		sv.Reach = Line{Failed, locales.ConnNotAMDLServer()}
		return sv
	}
	sv.State = Ready
	sv.Reach = Line{Ready, fmt.Sprintf("amdl %s · %d ms", sys.Version, sv.Taken.Milliseconds())}
	if !Compatible(sys.Version, mine) {
		sv.Reach = Line{Failed, locales.SetupServerNeedsMajor(sys.Version, major(mine))}
	}
	sv.Folder = folderLine(sys.Storage)
	ws, err := c.WrapperStatus(ctx)
	switch {
	case err != nil:
		sv.Account = Line{Failed, locales.SetupServerNoWrapper(friendlyShort(err))}
	case !ws.Ready:
		sv.Account = Line{Working, locales.SetupServerWrapperStarting()}
	case !ws.LoggedIn:
		sv.Account = Line{Missing, locales.SetupNotSignedIn()}
	default:
		// A backend older than the accounts list says the regions.
		list, _ := c.ListAccounts(ctx)
		sv.Account = Line{Ready, AccountText(list.Accounts, ws.Regions)}
	}
	return sv
}

// AccountText names the accounts by Apple ID and region, else the regions
// the wrapper serves, or says one is signed in when it names neither.
func AccountText(accounts []client.Account, regions []string) string {
	parts := []string{}
	for _, a := range accounts {
		if l := region.Label(a.Name, a.Region, ""); l != "" {
			parts = append(parts, l)
		}
	}
	if len(parts) == 0 {
		for _, r := range regions {
			parts = append(parts, region.Name(r))
		}
	}
	if len(parts) == 0 {
		return locales.StatusSignedIn()
	}
	return strings.Join(parts, ", ")
}

func folderLine(storage []client.Storage) Line {
	for _, st := range storage {
		if st.Name != "downloads_dir" {
			continue
		}
		return FolderLine(st)
	}
	return Line{Unchecked, ""}
}

// FolderLine reports a downloads folder: its path and free space, nearly
// full below lowSpace.
func FolderLine(st client.Storage) Line {
	switch {
	case st.Error != "":
		return Line{Failed, st.Path + " · " + st.Error}
	case st.TotalBytes > 0 && st.FreeBytes < lowSpace:
		return Line{Missing, locales.SetupFolderFree(st.Path, format.Bytes(st.FreeBytes))}
	case st.TotalBytes > 0:
		return Line{Ready, locales.SetupFolderFree(st.Path, format.Bytes(st.FreeBytes))}
	}
	return Line{Ready, st.Path}
}

// Compatible reports whether a client of version mine can use a server of
// version theirs: the same major version, or either one a development build.
func Compatible(theirs, mine string) bool {
	a, b := major(theirs), major(mine)
	return a <= 0 || b <= 0 || a == b
}

// major is a release's major version, 0 for a development build.
func major(v string) int {
	v = strings.TrimPrefix(v, "v")
	n, err := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
	if err != nil || strings.Contains(v, "-dev") {
		return 0
	}
	return n
}

func friendlyShort(err error) string {
	if s := mode.FriendlyConnErr(err); s != "" {
		if len(s) > 60 {
			return s[:57] + "…"
		}
		return s
	}
	return short(err)
}

func short(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 && len(s) > 60 {
		s = s[i+2:]
	}
	if len(s) > 60 {
		s = s[:57] + "…"
	}
	return s
}
