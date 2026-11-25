// Package update syncs a game folder with a signed manifest published on a static web server.
//
// Server layout (base URL, e.g. https://updates.example.org/keldurn/):
//
//	manifest.json          {"manifest": "<JSON text>", "signature": "<base64 ed25519 over that text>"}
//	objects/<sha256>       file content, gzip-compressed, addressed by the SHA-256 of the uncompressed bytes
//
// The manifest lists components ("game", "addons", "loader"); each is a set of files with paths
// relative to the install folder. The "loader" component holds the loader's own executable.
package update

import (
	"crypto/ed25519"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// LoaderComponent is the component that carries the loader executable itself.
const LoaderComponent = "loader"

// GameComponent is the component whose Launch tells the loader what to start.
const GameComponent = "game"

// StateDir is the loader's own folder inside the install folder; manifests may not write into it.
// It keeps the pre-rename name so existing installs keep their state.
const StateDir = ".keldurn-loader"

//go:embed trusted.pub
var trustedKey string

type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Packed int64  `json:"packed"` // size of objects/<sha256> on the server
}

type Launch struct {
	Exe  string   `json:"exe"`
	Args []string `json:"args"`
}

type Component struct {
	Version string  `json:"version"`
	Files   []File  `json:"files"`
	Launch  *Launch `json:"launch,omitempty"`
}

type Manifest struct {
	Format     int                   `json:"format"`
	Serial     int64                 `json:"serial"`
	Published  string                `json:"published"`
	Components map[string]*Component `json:"components"`
}

type envelope struct {
	Manifest  string `json:"manifest"`
	Signature string `json:"signature"`
}

// TrustedKey returns the publisher key compiled into the loader.
func TrustedKey() (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(trustedKey))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("в загрузчик не встроен ключ издателя (internal/update/trusted.pub)")
	}
	return ed25519.PublicKey(raw), nil
}

// OpenEnvelope checks the signature on a downloaded manifest.json and parses the manifest.
func OpenEnvelope(data []byte, key ed25519.PublicKey) (*Manifest, error) {
	var env envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("manifest.json повреждён: %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(env.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, errors.New("manifest.json: неверная подпись")
	}
	if !ed25519.Verify(key, []byte(env.Manifest), sig) {
		return nil, errors.New("manifest.json: подпись не совпадает — файл подменён или подписан другим ключом")
	}
	var m Manifest
	if err := json.Unmarshal([]byte(env.Manifest), &m); err != nil {
		return nil, fmt.Errorf("manifest.json: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate rejects anything that could write outside the install folder or is ambiguous.
func (m *Manifest) Validate() error {
	if m.Format != 1 {
		return fmt.Errorf("manifest: формат %d не поддерживается этой версией загрузчика", m.Format)
	}
	seen := map[string]string{}
	for name, c := range m.Components {
		if c == nil {
			return fmt.Errorf("manifest: пустой компонент %q", name)
		}
		if name == LoaderComponent && len(c.Files) != 1 {
			return errors.New("manifest: компонент loader должен содержать ровно один файл")
		}
		for _, f := range c.Files {
			if len(f.SHA256) != 64 || !isHex(f.SHA256) {
				return fmt.Errorf("manifest: %s: неверный sha256", f.Path)
			}
			if f.Size < 0 || f.Packed < 0 {
				return fmt.Errorf("manifest: %s: неверный размер", f.Path)
			}
			if name == LoaderComponent {
				continue // written over the running executable, not under the install folder
			}
			if err := CheckPath(f.Path); err != nil {
				return err
			}
			key := strings.ToLower(f.Path)
			if other, dup := seen[key]; dup {
				return fmt.Errorf("manifest: %s указан дважды (%s)", f.Path, other)
			}
			seen[key] = name
		}
		if c.Launch != nil {
			if err := CheckPath(c.Launch.Exe); err != nil {
				return err
			}
		}
	}
	return nil
}

// CheckPath accepts only plain relative slash-separated paths that stay inside the install folder
// and are valid file names on Windows.
func CheckPath(p string) error {
	bad := func(why string) error {
		return fmt.Errorf("manifest: недопустимый путь %q (%s)", p, why)
	}
	if p == "" || strings.HasPrefix(p, "/") {
		return bad("пустой или абсолютный")
	}
	if strings.ContainsAny(p, "\\:*?\"<>|") {
		return bad("запрещённый символ")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return bad("пустой сегмент или ..")
		}
		if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return bad("точка или пробел в конце имени")
		}
		for _, r := range seg {
			if r < 0x20 {
				return bad("управляющий символ")
			}
		}
		base := strings.ToUpper(seg)
		if i := strings.IndexByte(base, '.'); i >= 0 {
			base = base[:i]
		}
		switch base {
		case "CON", "PRN", "AUX", "NUL",
			"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
			"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
			return bad("зарезервированное имя Windows")
		}
	}
	if first := strings.ToLower(strings.SplitN(p, "/", 2)[0]); first == StateDir {
		return bad("служебная папка загрузчика")
	}
	return nil
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}
