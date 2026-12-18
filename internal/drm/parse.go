package drm

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/playready"
	"github.com/SyngUp/amcore-hiro-go/widevine"
)

type parsedCredential struct {
	meta      Credential
	ext       string
	playReady *playready.Device
	widevine  *widevine.Device
}

// ParseAndValidate auto-detects PlayReady (.prd v2/v3) or Widevine (.wvd v2)
// credentials by file header magic and runs offline structural, key-pairing,
// and (for PlayReady) Microsoft root BCERT certificate-chain verification.
func ParseAndValidate(fileName string, raw []byte, now time.Time) (*parsedCredential, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: empty file", ErrInvalid)
	}
	if len(raw) > MaxFileBytes {
		return nil, ErrTooLarge
	}
	cleanName := sanitizeFileName(fileName)
	if len(raw) >= 4 && raw[0] == 'P' && raw[1] == 'R' && raw[2] == 'D' {
		return parsePlayReady(cleanName, raw, now)
	}
	if len(raw) >= 4 && raw[0] == 'W' && raw[1] == 'V' && raw[2] == 'D' {
		return parseWidevine(cleanName, raw, now)
	}
	return nil, ErrUnsupported
}

func parsePlayReady(fileName string, raw []byte, now time.Time) (*parsedCredential, error) {
	dev, err := playready.ParsePRD(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := dev.VerifyCertificateChain(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	secLevel := fmt.Sprintf("SL%d", dev.SecurityLevel)
	maxQ := Quality1080p
	if dev.SecurityLevel >= playready.SecurityLevel3000 {
		maxQ = Quality2160p
	}

	name := buildPlayReadyName(dev, fileName)
	var expiresAt string
	depth := 0
	if dev.CertChain != nil {
		depth = len(dev.CertChain.Certificates)
		if leaf := dev.CertChain.Leaf(); leaf != nil && leaf.ExpirationDate != 0 && leaf.ExpirationDate != 0xffffffff {
			expiresAt = time.Unix(int64(leaf.ExpirationDate), 0).UTC().Format(time.RFC3339)
		}
	}

	fp := fingerprintPlayReady(dev)
	meta := Credential{
		Kind:           KindPlayReady,
		Enabled:        true,
		Name:           name,
		FileName:       fileName,
		SecurityLevel:  secLevel,
		Manufacturer:   strings.TrimSpace(dev.Manufacturer),
		ModelName:      strings.TrimSpace(dev.ModelName),
		CertChainDepth: depth,
		ChainVerified:  true,
		ExpiresAt:      expiresAt,
		Fingerprint:    fp,
		Status:         StatusLocalOK,
		MaxQuality:     maxQ,
		VerifyDetail:   "Microsoft root chain verified",
		ImportedAt:     now.UTC().Format(time.RFC3339),
	}
	return &parsedCredential{meta: meta, ext: ".prd", playReady: dev}, nil
}

func parseWidevine(fileName string, raw []byte, now time.Time) (*parsedCredential, error) {
	dev, err := widevine.ParseWVD(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	secLevel := fmt.Sprintf("L%d", dev.SecurityLevel)
	maxQ := Quality1080p
	if dev.SecurityLevel == widevine.SecurityLevelL1 {
		maxQ = Quality2160p
	}

	name := buildWidevineName(dev, fileName)
	fp := fingerprintWidevine(dev)
	meta := Credential{
		Kind:          KindWidevine,
		Enabled:       true,
		Name:          name,
		FileName:      fileName,
		SecurityLevel: secLevel,
		SystemID:      dev.SystemID,
		ProviderID:    strings.TrimSpace(dev.ProviderID),
		Fingerprint:   fp,
		Status:        StatusLocalOK,
		MaxQuality:    maxQ,
		VerifyDetail:  "WVD v2 key pair verified",
		ImportedAt:    now.UTC().Format(time.RFC3339),
	}
	return &parsedCredential{meta: meta, ext: ".wvd", widevine: dev}, nil
}

func buildPlayReadyName(dev *playready.Device, fileName string) string {
	parts := make([]string, 0, 2)
	mfr := strings.TrimSpace(dev.Manufacturer)
	model := strings.TrimSpace(dev.ModelName)
	num := strings.TrimSpace(dev.ModelNumber)
	if mfr != "" {
		parts = append(parts, mfr)
	}
	if num != "" && !strings.EqualFold(num, mfr) {
		parts = append(parts, num)
	} else if model != "" && !strings.EqualFold(model, mfr) {
		parts = append(parts, model)
	}
	if len(parts) > 0 {
		return strings.Join(parts, " ")
	}
	if stem := strings.TrimSuffix(fileName, filepath.Ext(fileName)); stem != "" {
		return stem
	}
	return fmt.Sprintf("PlayReady SL%d", dev.SecurityLevel)
}

func buildWidevineName(dev *widevine.Device, fileName string) string {
	company := strings.TrimSpace(dev.Info("company_name"))
	model := strings.TrimSpace(dev.Info("model_name"))
	parts := make([]string, 0, 2)
	if company != "" {
		parts = append(parts, company)
	}
	if model != "" && !strings.EqualFold(model, company) {
		parts = append(parts, model)
	}
	if len(parts) > 0 {
		return strings.Join(parts, " ")
	}
	if dev.DeviceType == widevine.DeviceTypeChrome && dev.SystemID > 0 {
		return fmt.Sprintf("ChromeCDM %d", dev.SystemID)
	}
	if dev.SystemID > 0 {
		return fmt.Sprintf("Widevine SystemID %d", dev.SystemID)
	}
	if stem := strings.TrimSuffix(fileName, filepath.Ext(fileName)); stem != "" {
		return stem
	}
	return fmt.Sprintf("Widevine L%d", dev.SecurityLevel)
}

func fingerprintPlayReady(dev *playready.Device) string {
	h := sha256.New()
	h.Write([]byte("playready:"))
	if k := dev.EncryptionPublicKey(); k != nil {
		if der, err := x509.MarshalPKIXPublicKey(k); err == nil {
			h.Write(der)
		}
	}
	if k := dev.SigningPublicKey(); k != nil {
		if der, err := x509.MarshalPKIXPublicKey(k); err == nil {
			h.Write(der)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func fingerprintWidevine(dev *widevine.Device) string {
	h := sha256.New()
	h.Write([]byte("widevine:"))
	var id [4]byte
	binary.BigEndian.PutUint32(id[:], dev.SystemID)
	h.Write(id[:])
	if pub := dev.PublicKey(); pub != nil {
		if der, err := x509.MarshalPKIXPublicKey(pub); err == nil {
			h.Write(der)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func sanitizeFileName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	if name == "." || name == "/" || name == ".." {
		return ""
	}
	return name
}
