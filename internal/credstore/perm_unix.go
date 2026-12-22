//go:build unix

package credstore

import (
	"fmt"
	"log/slog"
	"os"
)

func warnInsecureKeyFilePerm(mode os.FileMode, path string, logger *slog.Logger) {
	if logger == nil {
		return
	}
	perm := mode.Perm()
	if perm&0o077 != 0 {
		logger.Warn("credential key file permissions are overly broad; recommend chmod 0600",
			"path", path,
			"mode", fmt.Sprintf("%04o", perm),
		)
	}
}
