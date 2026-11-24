package update

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// localFile caches what the loader last wrote at a path, so unchanged files are not re-hashed.
type localFile struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	MTime  int64  `json:"mtime"` // UnixNano
}

// State is the loader's memory of the install folder (<root>/.keldurn-loader/state.json).
type State struct {
	Serial   int64                `json:"serial"`
	Files    map[string]localFile `json:"files"` // every path the loader installed and owns
	Launch   *Launch              `json:"launch,omitempty"`
	Versions map[string]string    `json:"versions,omitempty"`
	DataDir  string               `json:"data_dir,omitempty"` // the official Keldurn data folder the player chose
}

func statePath(root string) string { return filepath.Join(root, StateDir, "state.json") }

// LoadState reads the state file; a missing file gives an empty state.
func LoadState(root string) (*State, error) {
	s := &State{Files: map[string]localFile{}}
	data, err := os.ReadFile(statePath(root))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, s); err != nil {
		// A damaged cache only costs a re-hash; ownership of old files is lost, nothing else.
		return &State{Files: map[string]localFile{}}, nil
	}
	if s.Files == nil {
		s.Files = map[string]localFile{}
	}
	return s, nil
}

// Save writes the state atomically.
func (s *State) Save(root string) error {
	dir := filepath.Join(root, StateDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	hideDir(dir)
	data, err := json.MarshalIndent(s, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "state-*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), statePath(root))
}
