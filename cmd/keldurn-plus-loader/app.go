// Command keldurn-plus-loader updates a Keldurn client folder from the publish server and starts the game.
//
// The install folder is the folder the loader executable sits in. The loader brings it in line with
// the signed manifest at the base URL (see internal/update), then starts the game component's
// launch command. On Windows it shows a small progress window; elsewhere it prints to the terminal.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"keldurn-plus-loader/internal/update"
)

var defaultBaseURL string // set by build.sh for a release channel

var version = "dev" // set by build.sh

func baseURL() string {
	u := os.Getenv("KELDURN_UPDATE_URL")
	if u == "" {
		u = defaultBaseURL
	}
	if u != "" && !strings.HasSuffix(u, "/") {
		u += "/"
	}
	return u
}

func selfPath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p, nil
}

func syncOptions(root, self string, progress func(update.Progress)) (update.Options, error) {
	url := baseURL()
	if url == "" {
		return update.Options{}, errors.New("не задан адрес обновлений (KELDURN_UPDATE_URL)")
	}
	key, err := update.TrustedKey()
	if err != nil {
		return update.Options{}, err
	}
	return update.Options{
		BaseURL:   url,
		Root:      root,
		SelfPath:  self,
		Key:       key,
		UserAgent: "KeldurnPlusLoader/" + version,
		Progress:  progress,
	}, nil
}

// errNeedData means the launch command uses {data} and no official Keldurn data folder is known yet.
var errNeedData = errors.New("не найдена папка с данными Keldurn")

// errNotPublished means there is nothing to start: no game component has been installed yet.
var errNotPublished = errors.New("игра ещё не установлена: на сервере не опубликована сборка (компонент game)")

// dataDirFor normalises a folder the player points at to the game data of the official client.
// Since Keldurn moved to Turtle WoW (2026-11-27) that is the vd-native engine's MPQ chain,
// <home>\profile\client\Data, with the home at %LOCALAPPDATA%\Keldurn\vd-native by default. The
// player may point at the Keldurn folder, the vd-native home, its client folder, or Data itself.
func dataDirFor(dir string) (string, bool) {
	for _, c := range []string{
		filepath.Join(dir, "vd-native", "profile", "client", "Data"),
		filepath.Join(dir, "profile", "client", "Data"),
		filepath.Join(dir, "client", "Data"),
		filepath.Join(dir, "Data"),
		dir,
	} {
		if isDataDir(c) {
			return c, true
		}
	}
	return "", false
}

// dataArchives are archives every vd-native Data folder holds: the stock base set and Turtle's top
// patch. The pre-Turtle content store (KeldurnData\Data, objects and a manifest) does not match.
var dataArchives = []string{"dbc.MPQ", "interface.MPQ", "model.MPQ", "patch-Z.MPQ"}

func isDataDir(dir string) bool {
	for _, name := range dataArchives {
		if fi, err := os.Stat(filepath.Join(dir, name)); err != nil || !fi.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// findDataDir looks where the official launcher installs the game: %LOCALAPPDATA%\Keldurn\vd-native.
func findDataDir(root string) (string, bool) {
	if base := os.Getenv("LOCALAPPDATA"); base != "" {
		if d, ok := dataDirFor(filepath.Join(base, "Keldurn")); ok {
			return d, true
		}
	}
	return "", false
}

// gameCommand builds the launch command from the installed state.
// Placeholders in the manifest's arguments: {root} install folder, {data} Keldurn data folder.
func gameCommand(root string, st *update.State) (*exec.Cmd, error) {
	if st.Launch == nil {
		return nil, errNotPublished
	}
	needData := false
	for _, a := range st.Launch.Args {
		if strings.Contains(a, "{data}") {
			needData = true
		}
	}
	data := st.DataDir
	if needData && (data == "" || !isDataDir(data)) {
		d, ok := findDataDir(root)
		if !ok {
			return nil, errNeedData
		}
		data = d
		st.DataDir = d
		st.Save(root)
	}
	exe := filepath.Join(root, filepath.FromSlash(st.Launch.Exe))
	if _, err := os.Stat(exe); err != nil {
		return nil, fmt.Errorf("не найден %s: %w", exe, err)
	}
	r := strings.NewReplacer("{root}", root, "{data}", data)
	args := make([]string, len(st.Launch.Args))
	for i, a := range st.Launch.Args {
		args[i] = r.Replace(a)
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = root
	return cmd, nil
}

// startGame starts the game detached, its output going to <root>/logs/game-<time>.log.
func startGame(root string, cmd *exec.Cmd) error {
	logs := filepath.Join(root, "logs")
	if err := os.MkdirAll(logs, 0o755); err == nil {
		pruneLogs(logs, 10)
		if f, err := os.Create(filepath.Join(logs, "game-"+time.Now().Format("20060102-150405")+".log")); err == nil {
			fmt.Fprintf(f, "keldurn-plus-loader %s: %s %q\n", version, cmd.Path, cmd.Args[1:])
			cmd.Stdout, cmd.Stderr = f, f
			defer f.Close()
		}
	}
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("не удалось запустить игру: %w", err)
	}
	return cmd.Process.Release()
}

func pruneLogs(dir string, keep int) {
	m, _ := filepath.Glob(filepath.Join(dir, "game-*.log"))
	sort.Strings(m)
	for len(m) >= keep {
		os.Remove(m[0])
		m = m[1:]
	}
}

func humanMB(n int64) string { return fmt.Sprintf("%.1f", float64(n)/(1<<20)) }
