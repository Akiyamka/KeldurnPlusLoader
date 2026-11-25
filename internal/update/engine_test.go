package update

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func init() { retryDelay = time.Millisecond }

type server struct {
	t        *testing.T
	priv     ed25519.PrivateKey
	pub      ed25519.PublicKey
	mu       sync.Mutex
	manifest []byte
	objects  map[string][]byte
	gets     []string
	srv      *httptest.Server
}

func newServer(t *testing.T) *server {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	s := &server{t: t, priv: priv, pub: pub, objects: map[string][]byte{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.gets = append(s.gets, r.URL.Path)
		switch {
		case r.URL.Path == "/manifest.json" && s.manifest != nil:
			w.Write(s.manifest)
		case strings.HasPrefix(r.URL.Path, "/objects/"):
			if b, ok := s.objects[strings.TrimPrefix(r.URL.Path, "/objects/")]; ok {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func gz(b []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

// publish puts files (path -> content) into components and signs the manifest.
func (s *server) publish(serial int64, comps map[string]map[string]string, launch *Launch) {
	m := Manifest{Format: 1, Serial: serial, Components: map[string]*Component{}}
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, files := range comps {
		c := &Component{Version: "v" + name}
		for p, content := range files {
			b := []byte(content)
			packed := gz(b)
			s.objects[sum(b)] = packed
			c.Files = append(c.Files, File{Path: p, SHA256: sum(b), Size: int64(len(b)), Packed: int64(len(packed))})
		}
		if name == GameComponent {
			c.Launch = launch
		}
		m.Components[name] = c
	}
	s.manifest = s.sign(m)
}

func (s *server) sign(m Manifest) []byte {
	text, _ := json.Marshal(m)
	env, _ := json.Marshal(envelope{Manifest: string(text), Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(s.priv, text))})
	return env
}

func (s *server) objectGets() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, g := range s.gets {
		if strings.HasPrefix(g, "/objects/") {
			n++
		}
	}
	s.gets = nil
	return n
}

func (s *server) sync(t *testing.T, root, self string) (*Result, error) {
	t.Helper()
	return Sync(context.Background(), Options{BaseURL: s.srv.URL + "/", Root: root, SelfPath: self, Key: s.pub, Stall: 2 * time.Second})
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallUpdateRemove(t *testing.T) {
	s := newServer(t)
	root := t.TempDir()
	launch := &Launch{Exe: "game.exe", Args: []string{"--data", "{data}"}}
	s.publish(1, map[string]map[string]string{
		"game":   {"game.exe": "binary v1", "readme.txt": "same"},
		"addons": {"state/AddOns/pfUI/pfUI.lua": "pf v1", "state/AddOns/Old/Old.lua": "old", "state/AddOns/Copy/x.lua": "same"},
	}, launch)

	res, err := s.sync(t, root, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Updated) != 5 || read(t, filepath.Join(root, "state/AddOns/pfUI/pfUI.lua")) != "pf v1" {
		t.Fatalf("first install: %+v", res.Updated)
	}
	if read(t, filepath.Join(root, "readme.txt")) != "same" || read(t, filepath.Join(root, "state/AddOns/Copy/x.lua")) != "same" {
		t.Fatal("files sharing one object were not both installed")
	}
	if res.State.Launch == nil || res.State.Launch.Exe != "game.exe" {
		t.Fatalf("launch not stored: %+v", res.State.Launch)
	}
	if n := s.objectGets(); n != 4 {
		t.Fatalf("downloaded %d objects, want 4 (shared content once)", n)
	}

	// Nothing changed: no downloads.
	if res, err = s.sync(t, root, ""); err != nil || len(res.Updated) != 0 {
		t.Fatalf("idle sync: %v %+v", err, res)
	}
	if n := s.objectGets(); n != 0 {
		t.Fatalf("idle sync downloaded %d objects", n)
	}

	// Files the loader does not own survive; dropped ones go, with their empty folder.
	os.WriteFile(filepath.Join(root, "state/AddOns/Old/mine.txt"), []byte("player"), 0o644)
	os.MkdirAll(filepath.Join(root, "state/WTF"), 0o755)
	os.WriteFile(filepath.Join(root, "state/WTF/saved.lua"), []byte("sv"), 0o644)
	s.publish(2, map[string]map[string]string{
		"game":   {"game.exe": "binary v2", "readme.txt": "same"},
		"addons": {"state/AddOns/pfUI/pfUI.lua": "pf v2", "state/AddOns/Copy/x.lua": "same"},
	}, launch)
	res, err = s.sync(t, root, "")
	if err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(root, "game.exe")) != "binary v2" || read(t, filepath.Join(root, "state/AddOns/pfUI/pfUI.lua")) != "pf v2" {
		t.Fatal("update not applied")
	}
	if _, err := os.Stat(filepath.Join(root, "state/AddOns/Old/Old.lua")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dropped file still there")
	}
	if read(t, filepath.Join(root, "state/AddOns/Old/mine.txt")) != "player" || read(t, filepath.Join(root, "state/WTF/saved.lua")) != "sv" {
		t.Fatal("player files touched")
	}
	if len(res.Removed) != 1 {
		t.Fatalf("removed %v", res.Removed)
	}

	// A file damaged locally is repaired even though the cache says it is fine (size changes).
	os.WriteFile(filepath.Join(root, "game.exe"), []byte("broken"), 0o644)
	if _, err = s.sync(t, root, ""); err != nil || read(t, filepath.Join(root, "game.exe")) != "binary v2" {
		t.Fatalf("repair: %v", err)
	}

	// Staging is cleaned up.
	if _, err := os.Stat(filepath.Join(root, StateDir, "staging")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("staging left behind")
	}
}

func TestRejectsForgedAndOld(t *testing.T) {
	s := newServer(t)
	root := t.TempDir()
	s.publish(5, map[string]map[string]string{"addons": {"a.lua": "a"}}, nil)
	if _, err := s.sync(t, root, ""); err != nil {
		t.Fatal(err)
	}

	// Tampered manifest text.
	s.mu.Lock()
	s.manifest = bytes.Replace(s.manifest, []byte(`a.lua`), []byte(`b.lua`), 1)
	s.mu.Unlock()
	if _, err := s.sync(t, root, ""); err == nil || !strings.Contains(err.Error(), "подпись") {
		t.Fatalf("forged manifest accepted: %v", err)
	}

	// Validly signed but older than what is installed (replay).
	s.publish(4, map[string]map[string]string{"addons": {"a.lua": "old"}}, nil)
	if _, err := s.sync(t, root, ""); err == nil {
		t.Fatal("older manifest accepted")
	}
	if read(t, filepath.Join(root, "a.lua")) != "a" {
		t.Fatal("file changed by rejected manifest")
	}
}

func TestCorruptObjectLeavesOldFiles(t *testing.T) {
	s := newServer(t)
	root := t.TempDir()
	s.publish(1, map[string]map[string]string{"game": {"x": "one", "y": "two"}}, nil)
	if _, err := s.sync(t, root, ""); err != nil {
		t.Fatal(err)
	}
	s.publish(2, map[string]map[string]string{"game": {"x": "ONE", "y": "TWO"}}, nil)
	s.mu.Lock()
	s.objects[sum([]byte("TWO"))] = gz([]byte("evil"))
	s.mu.Unlock()
	_, err := s.sync(t, root, "")
	if !errors.Is(err, errCorrupt) {
		t.Fatalf("want corrupt error, got %v", err)
	}
	if read(t, filepath.Join(root, "x")) != "one" || read(t, filepath.Join(root, "y")) != "two" {
		t.Fatal("a failed update changed installed files")
	}
}

func TestOfflineIsNetError(t *testing.T) {
	s := newServer(t)
	s.srv.Close()
	_, err := s.sync(t, t.TempDir(), "")
	var ne *NetError
	if !errors.As(err, &ne) {
		t.Fatalf("want NetError, got %v", err)
	}
}

func TestSelfUpdate(t *testing.T) {
	s := newServer(t)
	root := t.TempDir()
	self := filepath.Join(root, "KeldurnPlusLoader.exe")
	os.WriteFile(self, []byte("loader v1"), 0o755)
	s.publish(1, map[string]map[string]string{"loader": {"KeldurnPlusLoader.exe": "loader v2"}}, nil)
	res, err := s.sync(t, root, self)
	if err != nil || !res.LoaderUpdated {
		t.Fatalf("self update: %v %+v", err, res)
	}
	if read(t, self) != "loader v2" || read(t, self+".old") != "loader v1" {
		t.Fatal("loader not swapped")
	}
	CleanupOldSelf(self)
	if res, err = s.sync(t, root, self); err != nil || res.LoaderUpdated {
		t.Fatalf("second run updated again: %v", err)
	}
}

func TestCheckPath(t *testing.T) {
	for _, p := range []string{"state/AddOns/pfUI/pfUI.lua", "game.exe", "a b/c.d"} {
		if err := CheckPath(p); err != nil {
			t.Errorf("%q rejected: %v", p, err)
		}
	}
	for _, p := range []string{"", "/etc/passwd", "../x", "a/../../x", `a\b`, "C:/x", "a//b", "con.txt", "x/NUL", "dir./f",
		".keldurn-loader/state.json", ".KELDURN-LOADER/x", "a:stream"} {
		if CheckPath(p) == nil {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestDuplicateCaseInsensitive(t *testing.T) {
	m := Manifest{Format: 1, Components: map[string]*Component{
		"game":   {Files: []File{{Path: "AddOns/x.lua", SHA256: strings.Repeat("a", 64)}}},
		"addons": {Files: []File{{Path: "addons/X.lua", SHA256: strings.Repeat("b", 64)}}},
	}}
	if m.Validate() == nil {
		t.Fatal("case-insensitive duplicate accepted")
	}
}

// A file already staged by an interrupted run is reused instead of downloaded again.
func TestResumesFromStaging(t *testing.T) {
	s := newServer(t)
	root := t.TempDir()
	s.publish(1, map[string]map[string]string{"addons": {"a.ogg": "voice A", "b.ogg": "voice B"}}, nil)
	staging := filepath.Join(root, StateDir, "staging")
	os.MkdirAll(staging, 0o755)
	os.WriteFile(filepath.Join(staging, sum([]byte("voice A"))), []byte("voice A"), 0o644)
	os.WriteFile(filepath.Join(staging, sum([]byte("voice B"))), []byte("half of B"), 0o644) // broken off mid-file
	os.WriteFile(filepath.Join(staging, strings.Repeat("0", 64)), []byte("stale"), 0o644)

	if _, err := s.sync(t, root, ""); err != nil {
		t.Fatal(err)
	}
	if n := s.objectGets(); n != 1 {
		t.Fatalf("downloaded %d objects, want 1 (A was already staged)", n)
	}
	if read(t, filepath.Join(root, "a.ogg")) != "voice A" || read(t, filepath.Join(root, "b.ogg")) != "voice B" {
		t.Fatal("wrong content")
	}
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("staging not cleaned after success")
	}
}

// Many files download in parallel and all land correctly.
func TestManyFiles(t *testing.T) {
	s := newServer(t)
	root := t.TempDir()
	files := map[string]string{}
	for i := 0; i < 300; i++ {
		files[fmt.Sprintf("Sounds/q/%d.ogg", i)] = fmt.Sprintf("line %d", i)
	}
	s.publish(1, map[string]map[string]string{"addons": files}, nil)
	res, err := s.sync(t, root, "")
	if err != nil || len(res.Updated) != 300 {
		t.Fatalf("%v, updated %d", err, len(res.Updated))
	}
	for p, c := range files {
		if read(t, filepath.Join(root, p)) != c {
			t.Fatalf("%s wrong", p)
		}
	}
}

// When one object is missing on the server, the run fails and installs nothing.
func TestMissingObjectFailsWhole(t *testing.T) {
	s := newServer(t)
	root := t.TempDir()
	files := map[string]string{}
	for i := 0; i < 50; i++ {
		files[fmt.Sprintf("f%d", i)] = fmt.Sprintf("c%d", i)
	}
	s.publish(1, map[string]map[string]string{"addons": files}, nil)
	s.mu.Lock()
	delete(s.objects, sum([]byte("c7")))
	s.mu.Unlock()
	if _, err := s.sync(t, root, ""); err == nil {
		t.Fatal("missing object not reported")
	}
	if _, err := os.Stat(filepath.Join(root, "f1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("files installed despite a failed download")
	}
}

// With state.json lost, files already in place are claimed again, so a later manifest can drop them.
func TestReclaimsAfterLostState(t *testing.T) {
	s := newServer(t)
	root := t.TempDir()
	s.publish(1, map[string]map[string]string{"addons": {"keep.lua": "k", "drop.lua": "d"}}, nil)
	if _, err := s.sync(t, root, ""); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(root, StateDir, "state.json"))
	if res, err := s.sync(t, root, ""); err != nil || len(res.Updated) != 0 {
		t.Fatalf("resync: %v %+v", err, res)
	}
	s.publish(2, map[string]map[string]string{"addons": {"keep.lua": "k"}}, nil)
	if _, err := s.sync(t, root, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "drop.lua")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("file not removed after state.json was lost")
	}
}
