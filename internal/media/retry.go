package media

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"amdl/internal/wrapper"
	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

type retryFailure struct {
	Attempt     int
	MaxAttempts int
	Delay       time.Duration
	WillRetry   bool
	Err         error
}

type nonRetryable interface {
	NonRetryable() bool
}

type retryDelayHint interface {
	RetryDelay() time.Duration
}

// isAccountFatalError reports account-level hard errors (10-device slot limit
// or expired Apple session) that remain after same-region failover is exhausted.
// Retrying the same phase or falling back to a lower codec cannot recover from
// these and would only waste bandwidth or overwrite the original error.
func isAccountFatalError(err error) bool {
	return errors.Is(err, wrapper.ErrDeviceLimitReached) ||
		errors.Is(err, wrapper.ErrSessionExpired) ||
		ampapi.IsUserTokenRejected(err)
}

// isLocalStorageFatalError reports deterministic local filesystem failures
// (read-only mount, permission denied, non-directory ancestor, full disk, or
// overlong path) where neither retries nor codec fallback can recover.
func isLocalStorageFatalError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, os.ErrPermission) ||
		errors.Is(err, ErrInsufficientDiskSpace) ||
		isPlatformStorageFatalError(err)
}

// checkOutputDir performs a lightweight pre-flight check on dir (or its
// nearest existing ancestor) before streaming media, ensuring the destination
// is not blocked by a regular file or an unwritable directory.
func checkOutputDir(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	cur := filepath.Clean(dir)
	for {
		info, err := os.Stat(cur)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("output directory %s: %w", cur, &fs.PathError{Op: "mkdir", Path: cur, Err: syscall.ENOTDIR})
			}
			if werr := checkDirWritable(cur); werr != nil {
				return fmt.Errorf("output directory %s: %w", cur, werr)
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("output directory %s: %w", dir, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return nil
		}
		cur = parent
	}
}

func isNonRetryableError(err error) bool {
	if isAccountFatalError(err) || isLocalStorageFatalError(err) || errors.Is(err, amcore.ErrRegionalUnavailable) {
		return true
	}
	var marker nonRetryable
	return errors.As(err, &marker) && marker.NonRetryable()
}

// clampAttempts normalizes a configured max-attempt count: values below 1
// behave as a single attempt (no retry).
func clampAttempts(maxAttempts int) int {
	if maxAttempts < 1 {
		return 1
	}
	return maxAttempts
}

func retryBackoff(attempt int) time.Duration {
	shift := attempt - 1
	if shift < 0 {
		shift = 0
	}
	if shift > 3 {
		shift = 3
	}
	base := time.Second * time.Duration(1<<shift)
	// Add up to 50% jitter so a batch of failures does not wake and hit the
	// same upstream again in lockstep.
	return base + time.Duration(rand.Int64N(int64(base/2)+1))
}

// retryValue runs op up to maxAttempts times (attempt counting starts at 1)
// and returns the number of attempts actually spent.
func retryValue[T any](
	ctx context.Context,
	maxAttempts int,
	delayFor func(int) time.Duration,
	op func(attempt int) (T, error),
	onFailure func(retryFailure),
) (T, int, error) {
	var zero T
	maximum := clampAttempts(maxAttempts)
	for attempt := 1; attempt <= maximum; attempt++ {
		value, err := op(attempt)
		if err == nil {
			return value, attempt, nil
		}
		if ctx.Err() != nil {
			return zero, attempt, err
		}
		nonRetryable := isNonRetryableError(err)
		willRetry := attempt < maximum && !nonRetryable
		reportedMaximum := maximum
		if nonRetryable {
			reportedMaximum = attempt
		}
		delay := time.Duration(0)
		if willRetry {
			delay = delayFor(attempt)
			var hint retryDelayHint
			if errors.As(err, &hint) && hint.RetryDelay() > delay {
				delay = hint.RetryDelay()
			}
		}
		if onFailure != nil {
			onFailure(retryFailure{Attempt: attempt, MaxAttempts: reportedMaximum, Delay: delay, WillRetry: willRetry, Err: err})
		}
		if !willRetry {
			return zero, attempt, err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return zero, attempt, ctx.Err()
		case <-timer.C:
		}
	}
	return zero, maximum, nil
}
