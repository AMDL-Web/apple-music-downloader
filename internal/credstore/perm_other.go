//go:build !unix

package credstore

import (
	"log/slog"
	"os"
)

func warnInsecureKeyFilePerm(os.FileMode, string, *slog.Logger) {}
