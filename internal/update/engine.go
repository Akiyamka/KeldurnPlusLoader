package update

import (
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Stage int

const (
	StageChecking Stage = iota
	StageDownloading
	StageInstalling
)

type Progress struct {
	Stage Stage
	Done  int64 // bytes downloaded so far (packed)
	Total int64 // bytes to download (packed)
	File  string
}

type Options struct {
	BaseURL   string // ends with "/"
	Root      string // install folder
	SelfPath  string // running loader executable; empty disables self-update
	Key       ed25519.PublicKey
	Client    *http.Client
	UserAgent string
	Progress  func(Progress) // called from the syncing goroutine; may be nil
	Stall     time.Duration  // abort a download that receives nothing for this long (default 60s)
}

type Result struct {
	Updated       []string // install paths written
	Removed       []string // install paths deleted because the manifest dropped them
	LoaderUpdated bool     // a new loader is in place for the next start
	State         *State
}

// NetError means the server could not be reached or the transfer broke off.
type NetError struct{ Err error }

func (e *NetError) Error() string {
	return "нет связи с сервером обновлений: " + e.Err.Error()
}
func (e *NetError) Unwrap() error { return e.Err }

// InUseError means a file could not be replaced because a running program holds it.
type InUseError struct{ Path string }

func (e *InUseError) Error() string {
	return "файл " + e.Path + " занят другой программой — скорее всего, игра уже запущена"
}

// Sync brings opt.Root in line with the published manifest.
// On error the install folder holds either the old or the new copy of every file, never a partial one.
func Sync(ctx context.Context, opt Options) (*Result, error) {
	if opt.Client == nil {
		opt.Client = &http.Client{Timeout: 2 * time.Hour}
	}
	if opt.Stall == 0 {
		opt.Stall = 60 * time.Second
	}
	e := &engine{opt: opt}
	return e.run(ctx)
}

type engine struct {
	opt      Options
	mu       sync.Mutex
	progress Progress
	lastEmit time.Time
}

func (e *engine) emit(force bool, update func(*Progress)) {
	e.mu.Lock()
	update(&e.progress)
	p := e.progress
	now := time.Now()
	send := force || now.Sub(e.lastEmit) >= 40*time.Millisecond
	if send {
		e.lastEmit = now
	}
	e.mu.Unlock()
	if send && e.opt.Progress != nil {
		e.opt.Progress(p)
	}
}

type job struct {
	file    File
	targets []string // install paths (or SelfPath for the loader) that receive this content
	self    bool
	staged  string
}

func (e *engine) run(ctx context.Context) (*Result, error) {
	root := e.opt.Root
	e.emit(true, func(p *Progress) { *p = Progress{Stage: StageChecking} })

	m, err := e.fetchManifest(ctx)
	if err != nil {
		return nil, err
	}
	st, err := LoadState(root)
	if err != nil {
		return nil, fmt.Errorf("не читается %s: %w", statePath(root), err)
	}
	if m.Serial < st.Serial {
		return nil, fmt.Errorf("на сервере манифест старее установленного (%d < %d); обновление пропущено", m.Serial, st.Serial)
	}

	// Plan: which files differ from what the manifest wants.
	want := map[string]File{} // lower-case path -> file
	byPath := map[string]string{}
	var jobs []*job
	bySHA := map[string]*job{}
	add := func(f File, target string, self bool) {
		if self {
			jobs = append(jobs, &job{file: f, targets: []string{target}, self: true})
			return
		}
		if j, ok := bySHA[f.SHA256]; ok && !j.self {
			j.targets = append(j.targets, target)
			return
		}
		j := &job{file: f, targets: []string{target}}
		bySHA[f.SHA256] = j
		jobs = append(jobs, j)
	}
	names := make([]string, 0, len(m.Components))
	for name := range m.Components {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		c := m.Components[name]
		if name == LoaderComponent {
			if e.opt.SelfPath == "" {
				continue
			}
			f := c.Files[0]
			have, _ := hashFile(e.opt.SelfPath)
			if have != f.SHA256 {
				add(f, e.opt.SelfPath, true)
			}
			continue
		}
		for _, f := range c.Files {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			key := strings.ToLower(f.Path)
			want[key] = f
			byPath[key] = f.Path
			have, err := st.localSHA(root, f.Path)
			if err != nil {
				return nil, err
			}
			if have != f.SHA256 {
				add(f, f.Path, false)
			}
		}
	}

	var remove []string
	for p := range st.Files {
		if _, keep := want[strings.ToLower(p)]; !keep {
			remove = append(remove, p)
		}
	}
	sort.Strings(remove)

	// Download everything first; nothing in the install folder changes until all of it is here.
	// Staged files survive a cancelled or broken run, so the next start only fetches the rest.
	staging := filepath.Join(root, StateDir, "staging")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, j := range jobs {
		name := j.file.SHA256
		if j.self {
			name = "self-" + name
		}
		j.staged = filepath.Join(staging, name)
		wanted[name] = true
	}
	if old, err := os.ReadDir(staging); err == nil {
		for _, d := range old {
			if !wanted[d.Name()] {
				os.RemoveAll(filepath.Join(staging, d.Name()))
			}
		}
	}

	var total int64
	for _, j := range jobs {
		total += j.file.Packed
	}
	e.emit(true, func(p *Progress) { *p = Progress{Stage: StageDownloading, Total: total} })
	if err := e.downloadAll(ctx, jobs); err != nil {
		return nil, err
	}

	// Install.
	e.emit(true, func(p *Progress) { p.Stage = StageInstalling; p.File = "" })
	res := &Result{State: st}
	var commitErr error
	for _, j := range jobs {
		if j.self {
			if replaceSelf(j.staged, e.opt.SelfPath) == nil {
				res.LoaderUpdated = true
			}
			continue
		}
		for n, target := range j.targets {
			src := j.staged
			if n < len(j.targets)-1 { // the last target takes the staged file itself, the rest get copies
				src = j.staged + ".copy"
				if err := copyFile(j.staged, src); err != nil {
					commitErr = err
					break
				}
			}
			if err := install(root, src, target); err != nil {
				commitErr = err
				break
			}
			st.remember(root, target, j.file.SHA256)
			res.Updated = append(res.Updated, target)
		}
		if commitErr != nil {
			break
		}
	}
	if commitErr == nil {
		for _, p := range remove {
			full := filepath.Join(root, filepath.FromSlash(p))
			if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
				if inUse(err) {
					commitErr = &InUseError{Path: p}
				} else {
					commitErr = err
				}
				break
			}
			delete(st.Files, p)
			res.Removed = append(res.Removed, p)
			pruneEmpty(root, filepath.Dir(full))
		}
	}
	if commitErr == nil {
		st.Serial = m.Serial
		st.Versions = map[string]string{}
		for name, c := range m.Components {
			st.Versions[name] = c.Version
		}
		st.Launch = nil
		if g := m.Components[GameComponent]; g != nil {
			st.Launch = g.Launch
		}
		// Ownership now matches the manifest exactly: drop paths it no longer lists, and claim the
		// ones that were already correct on disk (e.g. after state.json was lost), so a later
		// manifest that drops them can remove them.
		for p := range st.Files {
			if _, ok := want[strings.ToLower(p)]; !ok {
				delete(st.Files, p)
			}
		}
		for _, f := range want {
			if _, ok := st.Files[f.Path]; !ok {
				st.remember(root, f.Path, f.SHA256)
			}
		}
	}
	if err := st.Save(root); err != nil && commitErr == nil {
		commitErr = err
	}
	if commitErr != nil {
		return nil, commitErr
	}
	os.RemoveAll(staging)
	return res, nil
}

// downloadParallel is how many objects are fetched at once; thousands of small files
// (voice packs) would otherwise spend most of the time waiting on round trips.
const downloadParallel = 6

// downloadAll stages every job's content, reusing files already staged by an earlier run.
// The first error stops the remaining downloads.
func (e *engine) downloadAll(ctx context.Context, jobs []*job) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	queue := make(chan *job)
	var (
		wg       sync.WaitGroup
		errOnce  sync.Once
		firstErr error
	)
	fail := func(err error) {
		errOnce.Do(func() { firstErr = err; cancel() })
	}
	for w := 0; w < downloadParallel; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range queue {
				if ctx.Err() != nil {
					continue
				}
				if have, err := hashFile(j.staged); err == nil && have == j.file.SHA256 {
					e.emit(false, func(p *Progress) { p.Done += j.file.Packed; p.File = j.targets[0] })
					continue
				}
				if err := e.download(ctx, j); err != nil {
					fail(err)
				}
			}
		}()
	}
	for _, j := range jobs {
		if ctx.Err() != nil {
			break
		}
		queue <- j
	}
	close(queue)
	wg.Wait()
	if firstErr != nil {
		// A sibling cancelled by the first failure reports context.Canceled; the cause is firstErr,
		// unless the caller itself cancelled.
		return firstErr
	}
	return ctx.Err()
}

func (e *engine) get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	if e.opt.UserAgent != "" {
		req.Header.Set("User-Agent", e.opt.UserAgent)
	}
	resp, err := e.opt.Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &NetError{Err: err}
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("на сервере нет %s (404) — ещё ничего не опубликовано?", url)
		}
		return nil, &NetError{Err: fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)}
	}
	return resp, nil
}

func (e *engine) fetchManifest(ctx context.Context) (*Manifest, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := e.get(ctx, e.opt.BaseURL+"manifest.json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, &NetError{Err: err}
	}
	return OpenEnvelope(data, e.opt.Key)
}

func (e *engine) download(ctx context.Context, j *job) error {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt*attempt) * retryDelay):
			}
		}
		var got int64
		err := e.downloadOnce(ctx, j, func(n int64) {
			got += n
			e.emit(false, func(p *Progress) { p.Done += n; p.File = j.targets[0] })
		})
		if err == nil {
			return nil
		}
		e.emit(true, func(p *Progress) { p.Done -= got })
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lastErr = err
		var ne *NetError
		if !errors.As(err, &ne) && !errors.Is(err, errCorrupt) {
			return err
		}
	}
	return lastErr
}

// retryDelay is the base back-off between download attempts (tests shorten it).
var retryDelay = time.Second

var errCorrupt = errors.New("скачанный файл не совпадает с манифестом")

func (e *engine) downloadOnce(ctx context.Context, j *job, counted func(int64)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stalled atomic.Bool
	watchdog := time.AfterFunc(e.opt.Stall, func() { stalled.Store(true); cancel() })
	defer watchdog.Stop()

	resp, err := e.get(ctx, e.opt.BaseURL+"objects/"+j.file.SHA256)
	if err != nil {
		if stalled.Load() {
			return &NetError{Err: errors.New("сервер перестал отвечать")}
		}
		return err
	}
	defer resp.Body.Close()
	body := &countingReader{r: resp.Body, onRead: func(n int) { watchdog.Reset(e.opt.Stall); counted(int64(n)) }}
	zr, err := gzip.NewReader(body)
	if err != nil {
		return e.readErr(ctx, stalled.Load(), err, j)
	}
	out, err := os.OpenFile(j.staged, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(zr, j.file.Size+1))
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return e.readErr(ctx, stalled.Load(), err, j)
	}
	if n != j.file.Size || hex.EncodeToString(h.Sum(nil)) != j.file.SHA256 {
		return fmt.Errorf("%s: %w", j.targets[0], errCorrupt)
	}
	return nil
}

func (e *engine) readErr(ctx context.Context, stalled bool, err error, j *job) error {
	if stalled {
		return &NetError{Err: errors.New("сервер перестал отвечать")}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var pe *fs.PathError
	if errors.As(err, &pe) && pe.Path == j.staged {
		return err // local disk problem, not the network
	}
	if errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) {
		return fmt.Errorf("%s: %w", j.targets[0], errCorrupt)
	}
	return &NetError{Err: err}
}

type countingReader struct {
	r      io.Reader
	onRead func(int)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.onRead(n)
	}
	return n, err
}

// localSHA returns the SHA-256 of root/path, or "" if it does not exist.
func (s *State) localSHA(root, path string) (string, error) {
	full := filepath.Join(root, filepath.FromSlash(path))
	fi, err := os.Stat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if fi.IsDir() {
		return "", fmt.Errorf("%s — папка, а по манифесту там должен быть файл", full)
	}
	if c, ok := s.Files[path]; ok && c.Size == fi.Size() && c.MTime == fi.ModTime().UnixNano() {
		return c.SHA256, nil
	}
	sum, err := hashFile(full)
	if err != nil {
		return "", err
	}
	if _, owned := s.Files[path]; owned {
		s.Files[path] = localFile{SHA256: sum, Size: fi.Size(), MTime: fi.ModTime().UnixNano()}
	}
	return sum, nil
}

func (s *State) remember(root, path, sum string) {
	fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		return
	}
	s.Files[path] = localFile{SHA256: sum, Size: fi.Size(), MTime: fi.ModTime().UnixNano()}
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func install(root, src, path string) error {
	dst := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		if inUse(err) {
			return &InUseError{Path: path}
		}
		return err
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// replaceSelf swaps the running executable: Windows lets a running .exe be renamed but not overwritten.
func replaceSelf(staged, self string) error {
	old := self + ".old"
	os.Remove(old)
	if err := os.Rename(self, old); err != nil {
		return err
	}
	if err := os.Rename(staged, self); err != nil {
		os.Rename(old, self)
		return err
	}
	os.Chmod(self, 0o755)
	return nil
}

// CleanupOldSelf removes the previous loader left behind by a self-update.
func CleanupOldSelf(self string) { os.Remove(self + ".old") }

// pruneEmpty removes now-empty folders from dir up to (not including) root.
func pruneEmpty(root, dir string) {
	root = filepath.Clean(root)
	for {
		dir = filepath.Clean(dir)
		if dir == root || !strings.HasPrefix(dir, root+string(filepath.Separator)) {
			return
		}
		if os.Remove(dir) != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
