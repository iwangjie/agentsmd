// Package store reads and writes the files the app owns: a compiled AGENTS.md,
// the source text it is compiled from, the state they share, and backups. A
// global document keeps everything under the app's data directory; a project
// document keeps what a team must review inside the repository and the rest on
// this machine.
package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"agentsmd/internal/prompt"
)

// Store is the app's view of the two files it maintains and its sidecar
// state: RawPath holds what the author wrote, Path the compiled document agents
// read. Keeping the raw text in a file of its own is what lets the author
// reopen the app and keep editing prose that the compiler has since rewritten.
type Store struct {
	// Path of the compiled document.
	Path string
	// RawPath of the author's own text.
	RawPath string
	// StateDir holds preferences, rewrites and backups on this machine.
	StateDir string
	// ManifestPath is the decisions record a team commits, beside the two
	// documents. It is empty for the global document, whose decisions are
	// this machine's alone.
	ManifestPath string
	// Duplicate is a second document that also looks like this repository's
	// instructions, such as a root AGENTS.md left beside a newer
	// .agents/AGENTS.md. It is reported, never written.
	Duplicate string
	// Location is the document place a repository recorded for itself:
	// DocumentRoot or DocumentNested. It is empty when the repository never
	// chose, and for the global document, which has only one place.
	Location string

	lockPath string
}

// processAlive reports whether a PID still belongs to a running process.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

// New resolves the default locations: ~/.agents/AGENTS.md and the app's data
// directory.
func New(path, stateDir string) (*Store, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	if path == "" {
		path = filepath.Join(home, ".agents", "AGENTS.md")
	}
	if stateDir == "" {
		stateDir = filepath.Join(home, "Library", "Application Support", "AgentsMD")
	}
	return makeStore(&Store{
		Path:     path,
		RawPath:  filepath.Join(filepath.Dir(path), "AGENTS.raw.md"),
		StateDir: stateDir,
	})
}

// ProjectConfigDir is where a repository keeps what its team reviews.
const ProjectConfigDir = ".agents/configs/agentsmd"

// Document locations a repository may choose between. Root is where the
// AGENTS.md format puts the file and where every tool looks; Nested keeps it
// beside the source, which a repository chooses when it wants the whole tool
// directory in one place.
const (
	DocumentRoot   = "root"
	DocumentNested = "nested"
)

// ProjectDoc picks the file agents read in a repository, and the second file
// that also looks like instructions.
//
// A recorded choice wins, so a repository that moved its document keeps the
// new place on every machine. Without a record: the repository root is where
// the format is defined and where every tool looks, so a file already there is
// the document. A repository that keeps it in .agents keeps it there. When both
// exist, the one last written is the document and the other is reported as a
// leftover, so the app can say what to do with it.
func ProjectDoc(root string, recorded string) (path, duplicate string) {
	rootDoc := filepath.Join(root, "AGENTS.md")
	nestedDoc := filepath.Join(root, ".agents", "AGENTS.md")

	if recorded != "" {
		chosen := rootDoc
		if recorded == DocumentNested {
			chosen = nestedDoc
		}
		other := nestedDoc
		if chosen == nestedDoc {
			other = rootDoc
		}
		if _, exists := modTime(other); exists {
			return chosen, other
		}
		return chosen, ""
	}

	rootAt, rootExists := modTime(rootDoc)
	nestedAt, nestedExists := modTime(nestedDoc)
	switch {
	case rootExists && nestedExists:
		if nestedAt.After(rootAt) {
			return nestedDoc, rootDoc
		}
		return rootDoc, nestedDoc
	case nestedExists:
		return nestedDoc, ""
	default:
		return rootDoc, ""
	}
}

// DocumentExists reports whether either place a repository may keep its
// document already holds one. A repository with no document at all is new, and
// has nothing to decide about.
func (s *Store) DocumentExists() bool {
	if s.ManifestPath == "" {
		return true
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(s.RawPath))))
	for _, path := range []string{
		filepath.Join(root, "AGENTS.md"),
		filepath.Join(root, ".agents", "AGENTS.md"),
	} {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

// modTime reports when a file was last written, and whether it is a file at
// all.
func modTime(path string) (time.Time, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

// NewProject resolves a repository's layout: one document for agents, and a
// source file plus a decisions record beside it that the team commits.
func NewProject(root, stateDir string) (*Store, error) {
	dir := filepath.Join(root, filepath.FromSlash(ProjectConfigDir))
	manifestPath := filepath.Join(dir, "state.json")
	recorded := recordedLocation(manifestPath)
	path, duplicate := ProjectDoc(root, recorded)
	return makeStore(&Store{
		Path:         path,
		RawPath:      filepath.Join(dir, "source.md"),
		ManifestPath: manifestPath,
		Duplicate:    duplicate,
		Location:     recorded,
		StateDir:     stateDir,
	})
}

// recordedLocation reads the document location a repository committed, if any.
func recordedLocation(manifestPath string) string {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return ""
	}
	var m struct {
		Document string `json:"document"`
	}
	if json.Unmarshal(data, &m) != nil {
		return ""
	}
	return m.Document
}

func makeStore(s *Store) (*Store, error) {
	if s.StateDir == "" {
		return nil, errors.New("状态目录为空")
	}
	// The document's own directory is made here because a switch must be able
	// to write it at once; everything under the state directory likewise. The
	// source and its record are created by their first write, so opening a
	// repository leaves no empty folders in a checkout.
	dirs := []string{filepath.Dir(s.Path), filepath.Join(s.StateDir, "backups"), filepath.Join(s.StateDir, "cache")}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Settings is what the app remembers regardless of which document is open: the
// model, the projects it worked in, and the one it was showing.
type Settings struct {
	Model  string   `json:"model"`
	Recent []Recent `json:"recent"`
	// Active is the ID of the project the window was showing last, empty for
	// the global document. A launch starts where the author left off.
	Active string `json:"active"`
}

// Recent is one project the app can reopen.
type Recent struct {
	ID   string `json:"id"`
	Root string `json:"root"`
	Name string `json:"name"`
}

func (s *Store) settingsFile() string { return filepath.Join(s.StateDir, "settings.json") }

// LoadSettings reads the app's own settings. A missing file is a fresh install.
func (s *Store) LoadSettings() Settings {
	var st Settings
	data, err := os.ReadFile(s.settingsFile())
	if err != nil {
		return st
	}
	if json.Unmarshal(data, &st) != nil {
		return Settings{}
	}
	return st
}

// SaveSettings writes the app's own settings.
func (s *Store) SaveSettings(st Settings) error {
	if st.Recent == nil {
		st.Recent = []Recent{}
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.settingsFile(), append(data, '\n'))
}

// State is what this machine remembers between launches: the modules the user
// switched off, the transformations selected, the chosen model, the
// expectation last typed, and what it last published.
type State struct {
	Disabled []prompt.Module `json:"disabled"`
	Options  prompt.Options  `json:"options"`
	Model    string          `json:"model"`
	Want     string          `json:"want"`
	// Organized keeps each module's rewrite next to the hash it was made
	// from, so a restart reuses it instead of spending model calls.
	Organized []prompt.Module `json:"organized"`
	// Published holds the hash of each section as this machine last wrote it.
	// Comparing it with the file tells a teammate's edit from our own.
	Published map[string]string `json:"published"`
}

func (s *Store) stateFile() string { return filepath.Join(s.StateDir, "state.json") }

// LoadState reads this machine's state. A missing or unreadable file yields the
// defaults, so a fresh install starts with every rewrite switched on; a file
// that exists keeps exactly the choices it recorded.
func (s *Store) LoadState() State {
	data, err := os.ReadFile(s.stateFile())
	if err != nil {
		return State{Options: prompt.DefaultOptions()}
	}
	var st State
	if json.Unmarshal(data, &st) != nil {
		return State{Options: prompt.DefaultOptions()}
	}
	return st
}

// SaveState writes this machine's state.
func (s *Store) SaveState(st State) error {
	if st.Disabled == nil {
		st.Disabled = []prompt.Module{}
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.stateFile(), data)
}

// Section is one entry of the committed manifest: which module of the source it
// stands for, the heading it publishes, and the two hashes that make a conflict
// detectable without any machine's private state. PublishedHash is the hash of
// the text this section had in the compiled document when the record was
// written, so a committed file that no longer matches it was changed outside
// the app.
type Section struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	SourceHash    string `json:"sourceHash"`
	PublishedHash string `json:"publishedHash"`
	Enabled       bool   `json:"enabled"`
}

// Manifest is the part of the app's state a team reviews: the transformations
// it agreed on and the switch of every section. It travels with the source so
// a fresh clone publishes without asking a model anything and sees no diff of
// its own making.
type Manifest struct {
	Version  int            `json:"version"`
	Options  prompt.Options `json:"options"`
	Sections []Section      `json:"sections"`
	// Document is where the repository keeps its AGENTS.md: "root" or
	// "nested". It travels with the source so every clone edits the same file
	// instead of having to guess from what happens to be on disk.
	Document string `json:"document,omitempty"`
}

// Relocate points the store at the document location the author chose. Moving
// to the nested place removes the root file, because two documents in one
// repository is the state this decision exists to end; the caller archives the
// text before asking for the move.
func (s *Store) Relocate(location string) error {
	// The source sits at <root>/.agents/configs/agentsmd/source.md, four
	// levels below the repository root.
	root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(s.RawPath))))
	rootDoc := filepath.Join(root, "AGENTS.md")
	nestedDoc := filepath.Join(root, ".agents", "AGENTS.md")

	switch location {
	case DocumentNested:
		data, err := os.ReadFile(rootDoc)
		if err == nil {
			if err := os.MkdirAll(filepath.Dir(nestedDoc), 0o755); err != nil {
				return err
			}
			if err := writeAtomic(nestedDoc, data); err != nil {
				return err
			}
			if err := os.Remove(rootDoc); err != nil && !errors.Is(err, os.ErrNotExist) {
				// The copy landed, so the root file has to go: leaving both is
				// the duplicate this migration removes.
				return err
			}
		}
		s.Path = nestedDoc
		s.Location = DocumentNested
	case DocumentRoot:
		data, err := os.ReadFile(nestedDoc)
		if err == nil {
			if err := writeAtomic(rootDoc, data); err != nil {
				return err
			}
			if err := os.Remove(nestedDoc); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		s.Path = rootDoc
		s.Location = DocumentRoot
	}
	s.Duplicate = ""
	return nil
}

// Archive keeps a copy of text in the backups directory, so text that is about
// to be replaced or moved can be recovered.
func (s *Store) Archive(text string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", nil
	}
	target := s.backupPath()
	if err := writeAtomic(target, []byte(text)); err != nil {
		return "", err
	}
	return target, nil
}

// ReadManifest returns the committed manifest. A store without one, such as the
// global document, reports false.
func (s *Store) ReadManifest() (Manifest, bool, error) {
	if s.ManifestPath == "" {
		return Manifest{}, false, nil
	}
	data, err := os.ReadFile(s.ManifestPath)
	if errors.Is(err, os.ErrNotExist) {
		return Manifest{Version: 1}, false, nil
	}
	if err != nil {
		return Manifest{}, false, err
	}
	var m Manifest
	if json.Unmarshal(data, &m) != nil {
		return Manifest{Version: 1}, false, nil
	}
	if m.Version == 0 {
		m.Version = 1
	}
	return m, true, nil
}

// WriteManifest records the team's decisions beside the source.
func (s *Store) WriteManifest(m Manifest) error {
	if s.ManifestPath == "" {
		return nil
	}
	if m.Version == 0 {
		m.Version = 1
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.ManifestPath, append(data, '\n'))
}

// ReadRaw returns the author's text. When the raw file does not exist yet, the
// compiled file on disk stands in for it: that is how a file written before
// the app existed becomes the first draft.
func (s *Store) ReadRaw() (string, bool, error) {
	data, err := os.ReadFile(s.RawPath)
	if err == nil {
		return string(data), true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	text, exists, err := s.ReadSource()
	if err != nil || !exists {
		return "", false, err
	}
	if err := writeAtomic(s.RawPath, []byte(text)); err != nil {
		return "", false, err
	}
	return text, true, nil
}

// WriteRaw saves the author's text. The mirror is written first, so the text
// survives a crash between the two writes; recovery reads it only when the raw
// file is missing or empty.
func (s *Store) WriteRaw(text string) error {
	if err := writeAtomic(s.mirrorPath(), []byte(text)); err != nil {
		return err
	}
	return writeAtomic(s.RawPath, []byte(text))
}

// ReadMirror returns the recovery copy of the raw text.
func (s *Store) ReadMirror() (string, bool, error) {
	data, err := os.ReadFile(s.mirrorPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return string(data), true, nil
}

func (s *Store) mirrorPath() string {
	return filepath.Join(s.StateDir, "AGENTS.raw.md")
}

// ReadSource returns the compiled file on disk, or an empty document when it
// does not exist yet.
func (s *Store) ReadSource() (string, bool, error) {
	data, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return string(data), true, nil
}

// Backup copies the current file into the backups directory and returns its
// path. It returns "" when there was nothing to copy.
func (s *Store) Backup() (string, error) {
	data, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	target := s.backupPath()
	if err := os.WriteFile(target, data, 0o644); err != nil {
		return "", err
	}
	return target, nil
}

// backupPath names the next free file in the backups directory, so two saves
// in the same second keep both versions.
func (s *Store) backupPath() string {
	dir := filepath.Join(s.StateDir, "backups")
	base := time.Now().Format("20060102-150405")
	target := filepath.Join(dir, base+".md")
	for i := 2; ; i++ {
		if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
			return target
		}
		target = filepath.Join(dir, fmt.Sprintf("%s-%d.md", base, i))
	}
}

// Write installs text as the global AGENTS.md, atomically.
func (s *Store) Write(text string) error {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o755); err != nil {
		return err
	}
	return writeAtomic(s.Path, []byte(text))
}

// Backup is one file in the backups directory.
type Backup struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
	Size int64     `json:"size"`
}

// Backups lists saved versions, newest first.
func (s *Store) Backups() []Backup {
	entries, err := os.ReadDir(filepath.Join(s.StateDir, "backups"))
	if err != nil {
		return []Backup{}
	}
	out := make([]Backup, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, Backup{Name: e.Name(), At: info.ModTime(), Size: info.Size()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out
}

// ReadBackup returns the text of a backup by name.
func (s *Store) ReadBackup(name string) (string, error) {
	if name != filepath.Base(name) || !strings.HasSuffix(name, ".md") {
		return "", errors.New("bad backup name")
	}
	data, err := os.ReadFile(filepath.Join(s.StateDir, "backups", name))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// Cache stores generated documents keyed by their inputs, so switching a
// module back and forth does not spend a model call on the same text.
type Cache struct{ dir string }

// Cache returns the cache in the store's state directory.
func (s *Store) Cache() *Cache { return &Cache{dir: filepath.Join(s.StateDir, "cache")} }

// Get returns the cached answer for key.
func (c *Cache) Get(key string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(c.dir, prompt.Hash(key)+".md"))
	if err != nil {
		return "", false
	}
	return string(data), true
}

// Put saves an answer for key.
func (c *Cache) Put(key, value string) {
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(c.dir, prompt.Hash(key)+".md"), []byte(value), 0o644)
}

// writeAtomic replaces path with data so that a crash at any moment leaves
// either the old file or the new one, never a truncated mix: the bytes go to a
// temporary file in the same directory, are flushed to the platter, renamed
// over the target, and the directory entry is flushed too. The result is read
// back, so a write that did not land reports an error instead of a success the
// next launch would contradict.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}

	tmp, err := os.CreateTemp(dir, ".agentsmd-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}

	written, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(written, data) {
		return fmt.Errorf("%s 写入后校验不一致", filepath.Base(path))
	}
	return nil
}

// Lock makes the running app the only writer of these files. A second window
// or a stale process would otherwise compile over the first one's work; the
// lock is an exclusive file holding the owner's PID, and a lock whose process
// is gone is taken over.
func (s *Store) Lock() error {
	path := filepath.Join(s.StateDir, "lock")
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			defer f.Close()
			_, werr := fmt.Fprintf(f, "%d\n", os.Getpid())
			s.lockPath = path
			return werr
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return err
		}
		pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if convErr != nil || !processAlive(pid) {
			_ = os.Remove(path)
			continue
		}
		return fmt.Errorf("AgentsMD 已在运行（进程 %d）", pid)
	}
	return errors.New("无法获取文件锁")
}

// Unlock releases the app's hold on its files.
func (s *Store) Unlock() {
	if s.lockPath != "" {
		_ = os.Remove(s.lockPath)
		s.lockPath = ""
	}
}
