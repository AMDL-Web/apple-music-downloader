package media

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

const resumeMetadataVersion = cdnhttp.ResumeStateVersion

type resumeMetadata = cdnhttp.ResumeState

func resumableDownloadPaths(dir, owner, resumeKey string) (string, string) {
	sum := sha256.Sum256([]byte(resumeKey))
	name := "resume-" + hex.EncodeToString(sum[:]) + ".mp4"
	path := filepath.Join(resumeOwnerDir(dir, owner), name)
	return path, path + ".json"
}

// resumeOwnerPrefix starts the name of every resume owner's folder.
const resumeOwnerPrefix = "resume-job-"

func resumeOwnerDir(dir, owner string) string {
	sum := sha256.Sum256([]byte(owner))
	return filepath.Join(dir, resumeOwnerPrefix+hex.EncodeToString(sum[:]))
}

func loadResumeCheckpoint(path, metadataPath, uri string) (int64, resumeMetadata) {
	return cdnhttp.LoadResumeState(path, metadataPath, uri)
}

func sourceFingerprint(uri string) string {
	return cdnhttp.SourceFingerprint(uri)
}

func writeResumeMetadata(path string, metadata resumeMetadata) error {
	return cdnhttp.SaveResumeState(path, metadata)
}

// cleanupResumableDownload removes one checkpoint and its metadata. It leaves
// the job's directory, even empty: a sibling track may have just created it
// and be about to open its own checkpoint there. cleanupResumeOwner removes
// the directory once the job is done with it.
func cleanupResumableDownload(path string) {
	cdnhttp.CleanupResumeState(path, "")
}

func cleanupResumeForKey(dir, owner, resumeKey string) {
	path, _ := resumableDownloadPaths(dir, owner, resumeKey)
	cleanupResumableDownload(path)
}

func cleanupResumeOwner(dir, owner string) {
	if dir == "" || owner == "" {
		return
	}
	_ = os.RemoveAll(resumeOwnerDir(dir, owner))
}

// cleanupEmptyResumeOwner removes the owner's resume directory only when it is
// already empty. Unlike cleanupResumeOwner, it never deletes checkpoints inside
// the directory, so it is safe after a record run ends (or pauses/fails without
// partial checkpoints left behind) while preserving any active resume files.
func cleanupEmptyResumeOwner(dir, owner string) {
	if dir == "" || owner == "" {
		return
	}
	_ = os.Remove(resumeOwnerDir(dir, owner))
}
