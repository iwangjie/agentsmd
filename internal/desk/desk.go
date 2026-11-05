// Package desk is the app's state. It keeps, for each scope, the author's own
// text and the compiled document agents read: the global file in ~/.agents and
// one file per repository. The compilation turns the raw text into modules and
// rewrites them per the settings and an optional instruction, without the
// author having to care how.
package desk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"agentsmd/internal/engine"
	"agentsmd/internal/project"
	"agentsmd/internal/prompt"
	"agentsmd/internal/store"

	"github.com/egoist/mygo"
)

// ScopeInfo names one document the app keeps: where it lives, how it is shown,
// and the identifier a project is remembered by.
type ScopeInfo struct {
	// Kind is "global" or "project".
	Kind string `json:"kind"`
	// ID is the project's stable identity, empty for the global document.
	ID string `json:"id"`
	// Name is the folder name of the project, or "全局" for the global file.
	Name string `json:"name"`
	// Root is the repository root of the project, empty for the global file.
	Root string `json:"root"`
	// Path and RawPath are the compiled document and the text it comes from.
	Path    string `json:"path"`
	RawPath string `json:"rawPath"`
	// DisplayPath is Path with the home directory shortened to ~.
	DisplayPath string `json:"displayPath"`
}

// Conflict is one section a teammate changed on disk while this machine also
// had unsaved work for it. Both versions are shown, and the author picks.
type Conflict struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Heading is the heading the section carries in the file on disk, which is
	// what a decision has to replace.
	Heading string `json:"heading"`
	// Mine is what this machine would publish; Disk is what the repository
	// holds now.
	Mine string `json:"mine"`
	Disk string `json:"disk"`
}

// Snapshot is everything the page draws. Bound methods return it whole, so the
// page keeps no copy of a fact the app owns.
type Snapshot struct {
	Path        string `json:"path"`
	RawPath     string `json:"rawPath"`
	DisplayPath string `json:"displayPath"`
	Exists      bool   `json:"exists"`

	// Scope is the document on screen; Scopes are the ones the app can switch
	// to, global first.
	Scope  ScopeInfo   `json:"scope"`
	Scopes []ScopeInfo `json:"scopes"`

	// Raw is the author's own text. The page edits this, and nothing
	// rewrites it.
	Raw string `json:"raw"`
	// Modules is the structure the compiled document is made of, kept
	// switched on or off. Each module carries its own rewrite and the hash of
	// the text that rewrite was made from.
	Modules []prompt.Module `json:"modules"`
	// Effective is the document agents read: the enabled modules as the model
	// last rewrote them.
	Effective string `json:"effective"`
	// Disk is the compiled document as it is now.
	Disk string `json:"disk"`
	// Merged is what a project's agents see: the global document followed by
	// the project's own. It is empty for the global scope.
	Merged string `json:"merged"`

	Options prompt.Options `json:"options"`
	Want    string         `json:"want"`

	Models  []engine.Model `json:"models"`
	Model   string         `json:"model"`
	Gateway engine.Status  `json:"gateway"`

	// Compiled is true when Effective came from a model rather than the raw
	// text alone; Compiling is true while a compile runs.
	Compiled    bool   `json:"compiled"`
	Compiling   bool   `json:"compiling"`
	CompileNote string `json:"compileNote"`

	Dirty bool `json:"dirty"`
	// RawStale is true when the source file changed on disk under us: the
	// page offers to reload instead of saving over a teammate's edit.
	RawStale bool `json:"rawStale"`
	// Duplicate is a second file in the repository that also looks like its
	// instructions, such as a root AGENTS.md beside a newer .agents/AGENTS.md.
	// The app edits one of them and names the other instead of writing to it.
	Duplicate string `json:"duplicate"`
	// Migrating is true when the repository's document came from a file the
	// author wrote by hand, before the app managed it. The page asks where the
	// document should live, because adopting it changes its role.
	Migrating bool `json:"migrating"`
	// Foreign is true when the compiled file changed outside the app, so the
	// next write would clobber it.
	Foreign   bool       `json:"foreign"`
	Conflicts []Conflict `json:"conflicts"`

	Backups    []store.Backup `json:"backups"`
	LastBackup string         `json:"lastBackup"`

	Message     string `json:"message"`
	MessageKind string `json:"messageKind"` // info | success | warning | error

	RawLines    int `json:"rawLines"`
	ResultLines int `json:"resultLines"`
	DiskLines   int `json:"diskLines"`
	Chars       int `json:"chars"`
	RawChars    int `json:"rawChars"`
	DiskChars   int `json:"diskChars"`
	Total       int `json:"total"`
	Enabled     int `json:"enabled"`
}

// Focus is emitted when the window comes to the front, so the page can offer
// to reload a file that changed outside the app.
var Focus = mygo.NewEvent[bool]("focused")

// Scope is emitted when the window was asked to show another document from
// outside the page, such as a folder on the command line or the file menu. The
// page answers by reading the snapshot.
var Scope = mygo.NewEvent[bool]("scope")

// Announce tells the window that another document was chosen for it.
func Announce(win *mygo.Window) {
	if win != nil {
		_ = Scope.Emit(win, true)
	}
}

// Service is the bound side of the app.
type Service struct {
	mu       sync.Mutex
	stateDir string
	win      *mygo.Window

	engine *engine.Gateway
	model  string

	models  []engine.Model
	gateway engine.Status

	settings store.Settings
	global   *doc
	projects map[string]*doc
	active   *doc
}

// New opens the store at the user's global AGENTS.md and loads the scopes it
// remembers.
func New(agentsPath, stateDir string) (*Service, error) {
	st, err := store.New(agentsPath, stateDir)
	if err != nil {
		return nil, err
	}
	gw := engine.New(stateDir)
	s := &Service{
		stateDir: stateDir,
		engine:   gw,
		global:   newDoc(st, prompt.GlobalScope()),
		projects: map[string]*doc{},
	}
	s.settings = st.LoadSettings()
	s.model = s.settings.Model
	if s.model == "" {
		s.model = gw.Model
	}
	if s.model != "" {
		gw.Choose(stateDir, s.model)
	}
	s.loadGlobal()
	s.active = s.global
	for _, recent := range s.settings.Recent {
		s.openRecorded(recent)
	}
	// A launch starts where the author left off: the project that was open,
	// or the global document when that project is gone.
	if s.settings.Active != "" {
		if d, ok := s.projects[s.settings.Active]; ok {
			s.active = d
		} else {
			s.settings.Active = ""
		}
	}
	return s, nil
}

func (s *Service) loadGlobal() {
	s.global.load()
}

// openRecorded reopens a project the app used before, without failing the
// launch when the folder is gone: a deleted checkout is a stale entry, not an
// error.
func (s *Service) openRecorded(recent store.Recent) {
	dir, err := project.Find(recent.Root)
	if err != nil || dir.ID != recent.ID {
		s.settings.Recent = withoutRecent(s.settings.Recent, recent.ID)
		if s.settings.Active == recent.ID {
			s.settings.Active = ""
		}
		return
	}
	d := s.loadProject(dir)
	if d != nil {
		s.projects[dir.ID] = d
	}
}

// loadProject reads one repository's document without touching the window. It
// is the one place a project is built, so opening from the menu, from the
// command line and from a remembered session build it the same way.
func (s *Service) loadProject(dir project.Dir) *doc {
	st, err := store.NewProject(dir.Root, s.scopeStateDir(dir.ID))
	if err != nil {
		return nil
	}
	d := newDoc(st, projectScope(dir))
	d.load()
	return d
}

// scopeStateDir keeps one project's rewrites, backups and recovery copy in a
// folder of its own, named by the project's stable identity.
func (s *Service) scopeStateDir(id string) string {
	return filepath.Join(s.stateDir, "scopes", id)
}

// Attach gives the service the window it publishes events to. It is a package
// function so it stays out of the page's bound surface.
func Attach(s *Service, win *mygo.Window) {
	s.mu.Lock()
	s.win = win
	s.mu.Unlock()
	win.OnFocus(func() {
		s.mu.Lock()
		w := s.win
		s.mu.Unlock()
		if w != nil {
			_ = Focus.Emit(w, true)
		}
	})
}

// UseGlobal switches the screen to the global document.
func (s *Service) UseGlobal() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.switchTo(s.global)
	return s.snapshot()
}

// OpenPath switches to the project that holds path, adding it to the remembered
// ones. The path may be a subdirectory: the repository root owns the document.
func (s *Service) OpenPath(path string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, err := project.Find(path)
	if err != nil {
		s.active.setMessage("打开失败："+err.Error(), "error")
		return s.snapshot()
	}
	s.openProjectLocked(dir)
	return s.snapshot()
}

// OpenProject asks for a folder and switches to it.
func (s *Service) OpenProject() Snapshot {
	paths, err := s.pickFolder()
	if err != nil {
		s.mu.Lock()
		s.active.setMessage("无法打开文件夹选择器："+err.Error(), "error")
		snap := s.snapshot()
		s.mu.Unlock()
		return snap
	}
	if len(paths) == 0 {
		s.mu.Lock()
		snap := s.snapshot()
		s.mu.Unlock()
		return snap
	}
	return s.OpenPath(paths[0])
}

func (s *Service) openProjectLocked(dir project.Dir) {
	if d, ok := s.projects[dir.ID]; ok {
		if d.store.RawPath == filepath.Join(dir.Root, filepath.FromSlash(store.ProjectConfigDir), "source.md") {
			s.remember(dir)
			s.switchTo(d)
			return
		}
		// Same repository identity, different checkout: reopen at the new path
		// so the window edits the files that exist.
		delete(s.projects, dir.ID)
	}
	st, err := store.NewProject(dir.Root, s.scopeStateDir(dir.ID))
	if err != nil {
		s.active.setMessage("打开失败："+err.Error(), "error")
		return
	}
	d := newDoc(st, projectScope(dir))
	d.load()
	s.projects[dir.ID] = d
	s.remember(dir)
	s.switchTo(d)
}

// remember keeps the project in the list the app offers next launch.
func (s *Service) remember(dir project.Dir) {
	s.settings.Recent = append([]store.Recent{{ID: dir.ID, Root: dir.Root, Name: dir.Name}},
		withoutRecent(s.settings.Recent, dir.ID)...)
	if len(s.settings.Recent) > 8 {
		s.settings.Recent = s.settings.Recent[:8]
	}
	s.global.store.SaveSettings(s.settings)
}

// Forget drops a project from the list. Its files stay where they are.
func (s *Service) Forget(id string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.projects[id]; ok && d == s.active {
		s.switchTo(s.global)
	}
	delete(s.projects, id)
	s.settings.Recent = withoutRecent(s.settings.Recent, id)
	if s.settings.Active == id {
		s.settings.Active = ""
	}
	s.global.store.SaveSettings(s.settings)
	return s.snapshot()
}

// switchTo points the window at another document, stopping the compile it
// leaves behind: one document compiles at a time, and the one on screen owns
// the model.
func (s *Service) switchTo(d *doc) {
	if s.active != nil {
		s.active.stopCompile()
	}
	s.active = d
	d.refresh()
	s.settings.Active = ""
	if d.scope.Root != "" {
		s.settings.Active = d.info.ID
	}
	s.global.store.SaveSettings(s.settings)
}

func withoutRecent(list []store.Recent, id string) []store.Recent {
	out := list[:0:0]
	for _, r := range list {
		if r.ID != id {
			out = append(out, r)
		}
	}
	return out
}

func projectScope(dir project.Dir) prompt.Scope {
	return prompt.Scope{Kind: "project", Root: dir.Root, Name: dir.Name}
}

// Snapshot returns the current state.
func (s *Service) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot()
}

func (s *Service) snapshot() Snapshot {
	d := s.active
	snap := Snapshot{
		Path:        d.store.Path,
		RawPath:     d.store.RawPath,
		DisplayPath: displayPath(d.store.Path),
		Exists:      d.fileExists,
		Scope:       d.info,
		Scopes:      s.scopeList(),
		Raw:         d.raw,
		Modules:     d.modules,
		Effective:   d.effective,
		Disk:        d.disk,
		Merged:      s.mergedLocked(d),
		Options:     d.options,
		Want:        d.want,
		Models:      s.models,
		Model:       s.model,
		Gateway:     s.gateway,
		Compiled:    d.compiledOK,
		Compiling:   d.compiling,
		CompileNote: d.compileNote,
		Dirty:       prompt.Normalize(d.effective) != prompt.Normalize(d.disk),
		RawStale:    d.rawStale,
		Duplicate:   d.store.Duplicate,
		Migrating:   d.migrating,
		Foreign:     d.foreign,
		Conflicts:   d.conflicts,
		Backups:     d.store.Backups(),
		LastBackup:  d.lastBackup,
		Message:     d.message,
		MessageKind: d.messageKind,
		RawLines:    prompt.LineCount(d.raw),
		ResultLines: prompt.LineCount(d.effective),
		DiskLines:   prompt.LineCount(d.disk),
		Chars:       len([]rune(d.effective)),
		RawChars:    len([]rune(d.raw)),
		DiskChars:   len([]rune(d.disk)),
		Total:       len(d.modules),
	}
	for _, m := range d.modules {
		if m.Enabled {
			snap.Enabled++
		}
	}
	if len(snap.Backups) > 15 {
		snap.Backups = snap.Backups[:15]
	}
	return snap
}

// scopeList is the global document followed by the remembered projects.
func (s *Service) scopeList() []ScopeInfo {
	out := []ScopeInfo{s.global.info}
	for _, recent := range s.settings.Recent {
		if d, ok := s.projects[recent.ID]; ok {
			out = append(out, d.info)
			continue
		}
		out = append(out, ScopeInfo{
			Kind:        "project",
			ID:          recent.ID,
			Name:        recent.Name,
			Root:        recent.Root,
			Path:        filepath.Join(recent.Root, ".agents", "AGENTS.md"),
			DisplayPath: displayPath(filepath.Join(recent.Root, ".agents", "AGENTS.md")),
		})
	}
	return out
}

// mergedLocked composes what an agent in the project reads: the global
// document, then the project's own. It is a preview, never a published file:
// the merge belongs to whichever agent reads both.
func (s *Service) mergedLocked(d *doc) string {
	if d.info.Kind != "project" {
		return ""
	}
	parts := []string{}
	if global := strings.TrimSpace(s.global.effective); global != "" {
		parts = append(parts, global)
	}
	if own := strings.TrimSpace(d.effective); own != "" {
		parts = append(parts, own)
	}
	return strings.Join(parts, "\n\n")
}

// RefreshGateway re-reads the model catalog. The page calls it on launch and
// when the gateway was unreachable, so a gateway started later is picked up
// without a restart.
func (s *Service) RefreshGateway(ctx context.Context) Snapshot {
	status := s.engine.Status(ctx)

	s.mu.Lock()
	defer s.mu.Unlock()
	wasUp := s.gateway.Reachable
	s.gateway = status
	s.models = status.Models
	if status.Reachable && !wasUp {
		s.active.setMessage("已连接模型服务，共 "+fmt.Sprint(len(status.Models))+" 个模型", "info")
	}
	s.gateway.Model = s.model
	s.active.applyCompiled()
	return s.snapshot()
}

// SetModel chooses the model the gateway should run. The choice is the app's,
// not one document's.
func (s *Service) SetModel(id string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.model = id
	s.engine.Choose(s.stateDir, id)
	s.settings.Model = id
	s.global.store.SaveSettings(s.settings)
	s.active.compileNote = ""
	s.active.applyCompiled()
	return s.snapshot()
}

// SetOptions selects what every compile of this document does.
func (s *Service) SetOptions(o prompt.Options) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.options = o
	s.active.applyCompiled()
	s.active.persist()
	return s.snapshot()
}

// SetWant stores an optional instruction for the next compile.
func (s *Service) SetWant(text string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.want = text
	s.active.applyCompiled()
	s.active.persist()
	return s.snapshot()
}

// SetRaw stores the author's text and re-parses it. It is the one call the page
// makes while typing, and it never waits for a model.
func (s *Service) SetRaw(text string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.setRaw(text)
	return s.snapshot()
}

// ToggleModule switches one module. The raw text keeps it; only the compiled
// document loses or gains it.
func (s *Service) ToggleModule(id string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.toggle(id)
	return s.snapshot()
}

// SetAll switches every module at once.
func (s *Service) SetAll(enabled bool) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.setAll(enabled)
	return s.snapshot()
}

// AddModule appends a module and writes the result.
func (s *Service) AddModule(title string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.addModule(title)
	return s.snapshot()
}

// RenameModule retitles a module in the raw text and writes the result.
func (s *Service) RenameModule(id, title string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.rename(id, title)
	return s.snapshot()
}

// DeleteModule removes a module, heading and body, from the raw text.
func (s *Service) DeleteModule(id string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.delete(id)
	return s.snapshot()
}

// Compile asks the model to turn the current modules into the document agents
// should read. It runs on the page's demand and again, coalesced, whenever the
// text changes while one runs.
func (s *Service) Compile(ctx context.Context) Snapshot {
	s.mu.Lock()
	d := s.active
	if d.compiling {
		d.queued = true
		s.mu.Unlock()
		return s.Snapshot()
	}
	if strings.TrimSpace(d.raw) == "" {
		d.setMessage("还没有内容可整理", "info")
		s.mu.Unlock()
		return s.Snapshot()
	}
	model := s.model
	if model == "" {
		d.setMessage("在设置里选择一个模型", "warning")
		s.mu.Unlock()
		return s.Snapshot()
	}

	// Only sections whose text moved since their rewrite go to the model. The
	// rest keep the answer they already have, so editing one section never
	// rewords the others.
	pending := make([]prompt.Module, 0, len(d.modules))
	for _, m := range d.modules {
		if prompt.Stale(m) {
			pending = append(pending, m)
		}
	}
	if len(pending) == 0 {
		s.mu.Unlock()
		return s.Snapshot()
	}
	options, want, scope := d.options, d.want, d.scope

	runCtx, cancel := context.WithCancel(ctx)
	d.compiling = true
	d.cancel = cancel
	s.mu.Unlock()

	instruction := prompt.BuildScopedModuleInstruction(scope, options, want)
	answers := make(map[string]string, len(pending))

	// Sections are independent, so they go to the model side by side. A
	// section that fails keeps the author's own text and leaves its
	// neighbours' answers intact.
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	slots := make(chan struct{}, 4)

	for _, m := range pending {
		cacheKey := d.inputs(m)
		if hit, ok := d.cache.Get(cacheKey); ok && strings.TrimSpace(hit) != "" {
			answers[m.ID] = hit
			continue
		}
		wg.Add(1)
		go func(m prompt.Module, cacheKey string) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()

			message := instruction + "\n---\n\n" + prompt.Compose([]prompt.Module{m})
			answer, err := s.ask(runCtx, model, message)
			if err == nil {
				d.cache.Put(cacheKey, answer)
				mu.Lock()
				answers[m.ID] = answer
				mu.Unlock()
				return
			}
			mu.Lock()
			if firstErr == nil && !errors.Is(err, context.Canceled) {
				firstErr = err
			}
			mu.Unlock()
		}(m, cacheKey)
	}
	wg.Wait()

	err := firstErr

	s.mu.Lock()
	if d != s.active {
		// The author switched documents while the model worked: the answers
		// belong to a document that is no longer on screen, so they are
		// stored where they were made and nothing else changes.
		d.compiling, d.queued, d.cancel = false, false, nil
		s.mu.Unlock()
		return s.Snapshot()
	}
	again := d.queued
	d.queued, d.compiling, d.cancel = false, false, nil
	if errors.Is(err, context.Canceled) {
		s.mu.Unlock()
		return s.Snapshot()
	}
	if err != nil {
		d.compileNote = friendlyError(err)
	}
	// A module that was edited again mid-flight keeps the answer only when it
	// still belongs to the text that answer was made from.
	for i := range d.modules {
		answer, ok := answers[d.modules[i].ID]
		if !ok {
			continue
		}
		d.modules[i] = prompt.Organize(d.modules[i], answer)
	}
	d.applyCompiled()
	if err == nil {
		d.compileNote = ""
	}
	// The rewrites are part of what the app remembers: a restart reuses them
	// instead of spending a model call on text that has not moved.
	d.persist()
	if d.writeCompiled() && err == nil {
		d.setMessage("已整理并写入 "+displayPath(d.store.Path), "success")
	}
	snap := s.snapshot()
	s.mu.Unlock()

	if again && d.hasStale() {
		// The author kept typing: one more pass for whatever moved, never a
		// second pass for text that already has its rewrite.
		return s.Compile(context.Background())
	}
	return snap
}

// ask sends one section and returns the text to publish. A gateway under load
// sometimes answers with nothing, which is not the same as a refusal: the
// request is retried once before the section is reported as failed.
func (s *Service) ask(ctx context.Context, model, message string) (string, error) {
	const attempts = 2
	var lastErr error
	for i := 0; i < attempts; i++ {
		raw, err := s.engine.Chat(ctx, model, message)
		if err == nil {
			answer := prompt.SanitizeOutput(raw)
			if strings.TrimSpace(answer) != "" {
				return answer, nil
			}
			lastErr = errors.New("模型没有返回内容")
		} else {
			lastErr = err
			if ctx.Err() != nil {
				return "", lastErr
			}
		}
	}
	return "", lastErr
}

// CancelCompile stops a compile in flight, for a quit or a reload.
func (s *Service) CancelCompile() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.stopCompile()
}

// Apply writes the compiled document now, for the ⌘S shortcut and the page's
// explicit command.
func (s *Service) Apply() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active.writeCompiled() {
		s.active.setMessage("已写入 "+displayPath(s.active.store.Path), "success")
	} else if s.active.foreign {
		s.active.setMessage("AGENTS.md 在别处被改动，未覆盖；重新读取后再写入", "warning")
	} else {
		s.active.setMessage("已是最新，无需写入", "info")
	}
	return s.snapshot()
}

// ResolveConflict settles one section a teammate changed: "disk" takes what
// the repository holds, "mine" publishes this machine's version over it.
func (s *Service) ResolveConflict(id, choice string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.resolve(id, choice)
	return s.snapshot()
}

// Migrate settles where a repository's document lives after the app adopted a
// file the author wrote by hand. "nested" moves it under .agents and removes
// the root file; "root" keeps it where the format puts it. Either way the old
// text is archived on this machine first.
func (s *Service) Migrate(location string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.Migrate(location)
	return s.snapshot()
}

// Reload reads both files again, dropping unsaved edits.
func (s *Service) Reload() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.reload()
	s.active.setMessage("已重新读取磁盘上的文件", "info")
	return s.snapshot()
}

// DiskChanged reports whether the compiled document changed outside the app.
func (s *Service) DiskChanged() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active.foreignNow()
}

// Restore puts a backup of the compiled document back on disk.
func (s *Service) Restore(name string) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active.restore(name)
	return s.snapshot()
}

// Reveal shows the compiled document in the file manager.
func (s *Service) Reveal() error {
	s.mu.Lock()
	path := s.active.store.Path
	s.mu.Unlock()
	return Reveal(path)
}

// RevealDuplicate shows the second document in a repository that has two, so
// the author can decide which one to keep and delete the other themselves.
func (s *Service) RevealDuplicate() error {
	s.mu.Lock()
	path := s.active.store.Duplicate
	s.mu.Unlock()
	if path == "" {
		return nil
	}
	return Reveal(path)
}

// RevealBackups opens the backups folder of the document on screen.
func (s *Service) RevealBackups() error {
	s.mu.Lock()
	dir := filepath.Join(s.active.store.StateDir, "backups")
	s.mu.Unlock()
	return mygoShellOpen(dir)
}

// Reveal shows a file in the file manager. It is a package function so the
// native menu can call it without a service value.
func Reveal(path string) error {
	mygoShellReveal(path)
	return nil
}

func displayPath(path string) string {
	home, err := os.UserHomeDir()
	if err == nil && strings.HasPrefix(path, home) {
		return "~" + strings.TrimPrefix(path, home)
	}
	return path
}
